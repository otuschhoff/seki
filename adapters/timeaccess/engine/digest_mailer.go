package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/adbind/ad/adcli"
	"github.com/otuschhoff/adbind/ad/adclient"
	ztclient "github.com/otuschhoff/ztmail/client"
)

const (
	defaultDigestSendTimeout = 30 * time.Second
	ztmailCloseTimeout       = 5 * time.Second
	maxSMTPPort              = 65535
)

type queuedDigestItem struct {
	QueueID      int64
	RecipientID  int
	RecipientStr string
	RecipientLog string
	RequestID    int64
	IsAbsence    bool
	Sender       string
}

// MailSender sends a single authenticated digest email with context timeout
// support (overridable in unit tests).
type MailSender func(ctx context.Context, from, to, subject, body string) error

// DigestMailerComponent drains dbo.SAMMELEMAIL + dbo.SAMMELEMAILEMPFAENGER,
// batches pending absence and time-correction notifications per recipient,
// and delivers authenticated digest emails via github.com/otuschhoff/ztmail.
type DigestMailerComponent struct {
	sql    SQLProvider
	cfg    DigestMailerConfig
	sender MailSender
}

// NewDigestMailerComponent constructs a DigestMailerComponent backed by ztmail.
func NewDigestMailerComponent(sqlStore SQLProvider, cfg DigestMailerConfig) *DigestMailerComponent {
	return &DigestMailerComponent{sql: sqlStore, cfg: cfg}
}

// ID returns the unique component identifier.
func (c *DigestMailerComponent) ID() string { return ComponentDigestMailer }

// Name returns the human-readable component name.
func (c *DigestMailerComponent) Name() string { return "Workflow Digest Mailer" }

// Description explains what DigestMailerComponent maintains.
func (c *DigestMailerComponent) Description() string {
	return "Batches queued portal approval notifications from dbo.SAMMELEMAIL and delivers authenticated ztmail digests"
}

// Run drains the digest queue and sends one authenticated email per recipient.
func (c *DigestMailerComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	items, err := c.loadQueuedItems(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if len(items) == 0 {
		return RunResult{Items: 0, Summary: "SAMMELEMAIL queue empty"}, nil
	}

	sendFn, cleanup, err := c.prepareSender(ctx, dryRun, logger)
	if err != nil {
		return RunResult{}, err
	}
	defer cleanup()

	byRecipient, order := groupQueuedByRecipient(items)
	sent := 0
	var deliveredIDs []int64
	for _, recID := range order {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RunResult{Items: sent}, fmt.Errorf("digest_mailer canceled: %w", ctxErr)
		}
		ids, didSend, sendErr := c.deliverRecipientBatch(ctx, recID, byRecipient[recID], dryRun, logger, sendFn)
		if sendErr != nil {
			return RunResult{Items: sent}, sendErr
		}
		if didSend {
			sent++
			deliveredIDs = append(deliveredIDs, ids...)
		}
	}

	if !dryRun && len(deliveredIDs) > 0 {
		// Delete only the exact queue IDs we delivered so notifications inserted
		// concurrently by the web portal during SMTP I/O are never lost.
		if err := c.deleteProcessedIDs(ctx, deliveredIDs); err != nil {
			return RunResult{Items: sent}, err
		}
	}
	verb := "sent"
	if dryRun {
		verb = "dry-run prepared"
	}
	return RunResult{
		Items:   sent,
		Summary: fmt.Sprintf("%s %d digest email(s) covering %d queued notification(s)", verb, sent, len(items)),
	}, nil
}

func (c *DigestMailerComponent) prepareSender(
	ctx context.Context,
	dryRun bool,
	logger *slog.Logger,
) (MailSender, func(), error) {
	if dryRun || c.sender != nil {
		return c.sender, func() {}, nil
	}
	// Open one AD/ztmail client for the whole recipient wave so AD DNS,
	// Kerberos credentials, and TLS trust config are reused across recipients.
	sess, err := openZTMailSession(ctx, c.cfg, logger)
	if err != nil {
		return nil, func() {}, err
	}
	cleanup := func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), ztmailCloseTimeout)
		defer closeCancel()
		if closeErr := sess.Close(closeCtx); closeErr != nil {
			logger.WarnContext(ctx, "failed closing ztmail AD client", "err", closeErr)
		}
	}
	return sess.send, cleanup, nil
}

func groupQueuedByRecipient(items []queuedDigestItem) (map[int][]queuedDigestItem, []int) {
	byRecipient := make(map[int][]queuedDigestItem, len(items))
	order := make([]int, 0, len(items))
	for _, it := range items {
		if _, seen := byRecipient[it.RecipientID]; !seen {
			order = append(order, it.RecipientID)
		}
		byRecipient[it.RecipientID] = append(byRecipient[it.RecipientID], it)
	}
	return byRecipient, order
}

func (c *DigestMailerComponent) deliverRecipientBatch(
	ctx context.Context,
	recID int,
	batch []queuedDigestItem,
	dryRun bool,
	logger *slog.Logger,
	sendFn MailSender,
) ([]int64, bool, error) {
	if len(batch) == 0 {
		return nil, false, nil
	}
	to := strings.TrimSpace(batch[0].RecipientStr)
	if to == "" {
		logger.WarnContext(ctx, "skipping digest for web user without email address", "wbid", recID, "items", len(batch))
		return nil, false, nil
	}
	from := strings.TrimSpace(c.cfg.From)
	if from == "" {
		from = strings.TrimSpace(batch[0].Sender)
	}
	subject := strings.TrimSpace(c.cfg.Subject)
	if subject == "" {
		subject = defaultDigestSubject
	}
	if dryRun {
		logger.InfoContext(ctx, "digest_mailer dry-run would send ztmail digest", "to", to, "items", len(batch))
		return nil, true, nil
	}
	if err := sendFn(ctx, from, to, subject, formatDigestBody(batch)); err != nil {
		return nil, false, fmt.Errorf("send digest to %s: %w", to, err)
	}
	ids := make([]int64, 0, len(batch))
	for _, it := range batch {
		ids = append(ids, it.QueueID)
	}
	return ids, true, nil
}

func (c *DigestMailerComponent) loadQueuedItems(ctx context.Context) ([]queuedDigestItem, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT E.id, R.empfaengerWb, COALESCE(LTRIM(RTRIM(P.PEMAIL)), ''),
		COALESCE(LTRIM(RTRIM(W.WBNAME)), ''), E.antragId, COALESCE(E.abwesenheit, 0), COALESCE(E.absenderAdresse, '')
		FROM dbo.SAMMELEMAIL E
		JOIN dbo.SAMMELEMAILEMPFAENGER R ON R.sammelEmailId = E.id
		LEFT JOIN dbo.WEBBENUTZER W ON W.WBID = R.empfaengerWb
		OUTER APPLY (
			SELECT TOP 1 P1.PEMAIL FROM dbo.PERSONAL P1
			WHERE P1.PEFINR = W.WBFINR AND P1.PENR = W.WBPENR
			ORDER BY P1.PEGUELTIG_AB DESC
		) P
		ORDER BY R.empfaengerWb, E.id`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("DigestMailer.LoadQueue", q, started, 0, err)
		return nil, fmt.Errorf("query SAMMELEMAIL queue: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []queuedDigestItem
	for rows.Next() {
		var it queuedDigestItem
		if err := rows.Scan(&it.QueueID, &it.RecipientID, &it.RecipientStr, &it.RecipientLog, &it.RequestID, &it.IsAbsence, &it.Sender); err != nil {
			return nil, fmt.Errorf("scan SAMMELEMAIL: %w", err)
		}
		out = append(out, it)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("DigestMailer.LoadQueue", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate SAMMELEMAIL: %w", rerr)
	}
	return out, nil
}

func (c *DigestMailerComponent) deleteProcessedIDs(ctx context.Context, ids []int64) error {
	seen := make(map[int64]bool, len(ids))
	const delRecipQ = `DELETE FROM dbo.SAMMELEMAILEMPFAENGER WHERE sammelEmailId = @id`
	const delMailQ = `DELETE FROM dbo.SAMMELEMAIL WHERE id = @id`
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := execTraced(ctx, c.sql, "DigestMailer.DeleteRecipients", delRecipQ, sql.Named("id", id)); err != nil {
			return err
		}
		if err := execTraced(ctx, c.sql, "DigestMailer.DeleteQueueItem", delMailQ, sql.Named("id", id)); err != nil {
			return err
		}
	}
	return nil
}

func formatDigestBody(items []queuedDigestItem) string {
	var b strings.Builder
	b.WriteString("Pending time-management workflow notifications:\r\n\r\n")
	for _, it := range items {
		kind := "Booking correction request"
		if it.IsAbsence {
			kind = "Absence request"
		}
		fmt.Fprintf(&b, "- %s #%d\r\n", kind, it.RequestID)
	}
	b.WriteString("\r\nPlease review the pending items in the Time Management portal.\r\n")
	return b.String()
}

func formatDigestRFC5322(from, to, subject, body string, now time.Time) []byte {
	cleanFrom := sanitizeHeader(from)
	cleanTo := sanitizeHeader(to)
	cleanSubj := sanitizeHeader(subject)

	var b strings.Builder
	if cleanFrom != "" {
		b.WriteString("From: ")
		b.WriteString(cleanFrom)
		b.WriteString("\r\n")
	}
	b.WriteString("To: ")
	b.WriteString(cleanTo)
	b.WriteString("\r\nDate: ")
	b.WriteString(now.UTC().Format(time.RFC1123Z))
	b.WriteString("\r\nSubject: ")
	b.WriteString(cleanSubj)
	b.WriteString("\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n")
	b.WriteString(body)
	return []byte(b.String())
}

type ztmailSession struct {
	ad     *adclient.Client
	mailer *ztclient.Client
	logger *slog.Logger
}

func (s *ztmailSession) Close(ctx context.Context) error {
	if s == nil || s.ad == nil {
		return nil
	}
	if err := s.ad.Close(ctx); err != nil {
		return fmt.Errorf("close ztmail AD owner: %w", err)
	}
	return nil
}

func (s *ztmailSession) send(ctx context.Context, from, to, subject, body string) error {
	cleanFrom := sanitizeHeader(from)
	cleanTo := sanitizeHeader(to)
	raw := formatDigestRFC5322(cleanFrom, cleanTo, subject, body, time.Now())

	res, err := s.mailer.Send(ctx, ztclient.Message{
		From:       cleanFrom,
		Recipients: []string{cleanTo},
		Data:       raw,
	})
	for _, warn := range res.Warnings {
		if s.logger != nil {
			s.logger.WarnContext(ctx, "ztmail submission warning", "warning", warn.Error())
		}
	}
	if err != nil {
		if errors.Is(err, ztclient.ErrDeliveryUncertain) {
			return fmt.Errorf("ztmail delivery uncertain (DATA started; check relay before retrying): %w", err)
		}
		return fmt.Errorf("ztmail send: %w", err)
	}
	if !res.Accepted {
		return errors.New("ztmail submission completed without relay DATA acceptance")
	}
	return nil
}

func parseZTMailRelayPort(rawRelay string, explicitPort int) (string, int, error) {
	relay := strings.TrimSpace(rawRelay)
	if relay == "" {
		return "", explicitPort, nil
	}
	if !strings.Contains(relay, ":") {
		return relay, explicitPort, nil
	}
	host, portStr, err := net.SplitHostPort(relay)
	if err != nil {
		return "", 0, fmt.Errorf("parse digest_mailer.relay %q: %w", rawRelay, err)
	}
	p, perr := strconv.Atoi(portStr)
	if perr != nil || p < 1 || p > maxSMTPPort {
		return "", 0, fmt.Errorf("invalid port in digest_mailer.relay %q", rawRelay)
	}
	if explicitPort > 0 && explicitPort != p {
		return "", 0, fmt.Errorf("digest_mailer.port (%d) conflicts with port in digest_mailer.relay (%d)", explicitPort, p)
	}
	return host, p, nil
}

func resolveZTMailAuthAndTLS(cfg DigestMailerConfig) (ztclient.AuthMode, ztclient.TLSMode, ztclient.TLSFiles, error) {
	authMode := ztclient.AuthMode(strings.ToLower(strings.TrimSpace(cfg.Auth)))
	if authMode == "" {
		authMode = ztclient.AuthGSSAPI
	}
	tlsMode := ztclient.TLSMode(strings.ToLower(strings.TrimSpace(cfg.TLSMode)))
	if tlsMode == "" {
		tlsMode = ztclient.TLSRequired
	}
	files := ztclient.TLSFiles{
		ClientCertPath: strings.TrimSpace(cfg.ClientCertPath),
		ClientKeyPath:  strings.TrimSpace(cfg.ClientKeyPath),
		CAPath:         strings.TrimSpace(cfg.TLSCA),
		RootMode:       ztclient.RootMode(strings.ToLower(strings.TrimSpace(cfg.TLSRootMode))),
	}
	if err := ztclient.ValidateTLSFiles(authMode, tlsMode, files); err != nil {
		return "", "", ztclient.TLSFiles{}, fmt.Errorf("validate digest_mailer ztmail config: %w", err)
	}
	return authMode, tlsMode, files, nil
}

func buildZTMailOptions(cfg DigestMailerConfig, ad *adclient.Client, logger *slog.Logger) (ztclient.Options, error) {
	domain := strings.TrimSpace(cfg.Domain)
	if domain == "" {
		return ztclient.Options{}, errors.New("digest_mailer.domain is required for ztmail")
	}
	authMode, tlsMode, files, err := resolveZTMailAuthAndTLS(cfg)
	if err != nil {
		return ztclient.Options{}, err
	}
	relay, port, err := parseZTMailRelayPort(cfg.Relay, cfg.Port)
	if err != nil {
		return ztclient.Options{}, err
	}
	clientCert, trust, err := ztclient.LoadAuthConfig(files)
	if err != nil {
		return ztclient.Options{}, fmt.Errorf("load digest_mailer TLS config: %w", err)
	}
	opts := ztclient.Options{
		AD:                ad,
		Auth:              authMode,
		ClientCertificate: clientCert,
		ServerTrust:       trust,
		Domain:            domain,
		Relay:             relay,
		Hostname:          strings.TrimSpace(cfg.Hostname),
		Port:              port,
		TLS:               tlsMode,
		Timeout:           defaultDigestSendTimeout,
		Logger:            logger,
	}
	if authMode == ztclient.AuthGSSAPI {
		opts.Realm = strings.TrimSpace(cfg.Realm)
		opts.SPN = strings.TrimSpace(cfg.SPN)
	}
	return opts, nil
}

func openZTMailADClient(cfg DigestMailerConfig, authMode ztclient.AuthMode, domain string, logger *slog.Logger) (*adclient.Client, error) {
	adCfg := adcli.ClientConfig{
		Domain: domain,
		Logger: logger,
	}
	if authMode != ztclient.AuthGSSAPI {
		ad, err := ztclient.NewDNSOnlyAD(adCfg)
		if err != nil {
			return nil, fmt.Errorf("init digest_mailer DNS-only AD client: %w", err)
		}
		return ad, nil
	}
	credCfg := adcli.CredentialConfig{
		Source:    strings.TrimSpace(cfg.CredSource),
		Keytab:    strings.TrimSpace(cfg.KeytabPath),
		CCache:    strings.TrimSpace(cfg.CCachePath),
		Principal: strings.TrimSpace(cfg.Principal),
		Realm:     strings.TrimSpace(cfg.Realm),
	}
	creds, err := credCfg.Build()
	if err != nil {
		return nil, fmt.Errorf("build digest_mailer Kerberos credentials: %w", err)
	}
	settings, err := adCfg.Build(creds)
	if err != nil {
		return nil, fmt.Errorf("build digest_mailer AD options: %w", err)
	}
	ad, err := adclient.NewAD(settings)
	if err != nil {
		return nil, fmt.Errorf("init digest_mailer AD client: %w", err)
	}
	return ad, nil
}

func openZTMailSession(ctx context.Context, cfg DigestMailerConfig, logger *slog.Logger) (*ztmailSession, error) {
	domain := strings.TrimSpace(cfg.Domain)
	if domain == "" {
		return nil, errors.New("digest_mailer.domain is required for ztmail")
	}
	authMode, _, _, err := resolveZTMailAuthAndTLS(cfg)
	if err != nil {
		return nil, err
	}
	ad, err := openZTMailADClient(cfg, authMode, domain, logger)
	if err != nil {
		return nil, err
	}
	closeAD := func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), ztmailCloseTimeout)
		_ = ad.Close(closeCtx)
		closeCancel()
	}

	opts, err := buildZTMailOptions(cfg, ad, logger)
	if err != nil {
		closeAD()
		return nil, err
	}
	mailer, err := ztclient.New(opts)
	if err != nil {
		closeAD()
		return nil, fmt.Errorf("init ztmail client: %w", err)
	}
	return &ztmailSession{ad: ad, mailer: mailer, logger: logger}, nil
}

func sanitizeHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}
