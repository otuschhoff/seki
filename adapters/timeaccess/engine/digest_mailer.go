package engine

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"time"
)

const defaultSMTPPort = "25"

type queuedDigestItem struct {
	QueueID      int64
	RecipientID  int
	RecipientStr string
	RecipientLog string
	RequestID    int64
	IsAbsence    bool
	Sender       string
}

// MailSender sends a single RFC 5322 email message (overridable in unit tests).
type MailSender func(addr, from, to, subject, body string) error

// DigestMailerComponent drains dbo.SAMMELEMAIL + dbo.SAMMELEMAILEMPFAENGER,
// batches pending absence and time-correction notifications per recipient,
// and delivers digest emails via SMTP.
type DigestMailerComponent struct {
	sql    SQLProvider
	cfg    DigestMailerConfig
	sender MailSender
}

// NewDigestMailerComponent constructs a DigestMailerComponent.
func NewDigestMailerComponent(sqlStore SQLProvider, cfg DigestMailerConfig) *DigestMailerComponent {
	c := &DigestMailerComponent{sql: sqlStore, cfg: cfg}
	c.sender = c.defaultSendMail
	return c
}

// ID returns the unique component identifier.
func (c *DigestMailerComponent) ID() string { return ComponentDigestMailer }

// Name returns the human-readable component name.
func (c *DigestMailerComponent) Name() string { return "Workflow Digest Mailer" }

// Description explains what DigestMailerComponent maintains.
func (c *DigestMailerComponent) Description() string {
	return "Batches queued portal approval notifications from dbo.SAMMELEMAIL and delivers periodic SMTP digests"
}

// Run drains the digest queue and sends one email per recipient.
func (c *DigestMailerComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	items, err := c.loadQueuedItems(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if len(items) == 0 {
		return RunResult{Items: 0, Summary: "SAMMELEMAIL queue empty"}, nil
	}

	byRecipient := make(map[int][]queuedDigestItem)
	var order []int
	for _, it := range items {
		if _, seen := byRecipient[it.RecipientID]; !seen {
			order = append(order, it.RecipientID)
		}
		byRecipient[it.RecipientID] = append(byRecipient[it.RecipientID], it)
	}

	sent := 0
	for _, recID := range order {
		batch := byRecipient[recID]
		if len(batch) == 0 {
			continue
		}
		to := strings.TrimSpace(batch[0].RecipientStr)
		if to == "" {
			logger.WarnContext(ctx, "skipping digest for web user without email address", "wbid", recID, "items", len(batch))
			continue
		}
		from := strings.TrimSpace(c.cfg.From)
		if from == "" {
			from = strings.TrimSpace(batch[0].Sender)
		}
		body := formatDigestBody(batch)
		if dryRun {
			logger.InfoContext(ctx, "digest_mailer dry-run would send email", "to", to, "items", len(batch))
			sent++
			continue
		}
		if err := c.sender(c.cfg.SMTPAddr, from, to, c.cfg.Subject, body); err != nil {
			return RunResult{Items: sent}, fmt.Errorf("send digest to %s: %w", to, err)
		}
		sent++
	}

	if !dryRun {
		if err := c.clearQueue(ctx); err != nil {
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

func (c *DigestMailerComponent) clearQueue(ctx context.Context) error {
	if err := execTraced(ctx, c.sql, "DigestMailer.ClearRecipients", `DELETE FROM dbo.SAMMELEMAILEMPFAENGER`); err != nil {
		return err
	}
	return execTraced(ctx, c.sql, "DigestMailer.ClearQueue", `DELETE FROM dbo.SAMMELEMAIL`)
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

func (c *DigestMailerComponent) defaultSendMail(addr, from, to, subject, body string) error {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return errors.New("digest_mailer.smtp_addr is not configured")
	}
	if !strings.Contains(addr, ":") {
		addr = net.JoinHostPort(addr, defaultSMTPPort)
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("parse smtp_addr %q: %w", addr, err)
	}
	cleanFrom := sanitizeHeader(from)
	cleanTo := sanitizeHeader(to)
	cleanSubj := sanitizeHeader(subject)
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		cleanFrom, cleanTo, cleanSubj, body)

	cl, err := smtp.Dial(addr)
	if err != nil {
		return fmt.Errorf("dial smtp %s: %w", addr, err)
	}
	defer func() { _ = cl.Close() }()

	if c.cfg.UseTLS {
		if ok, _ := cl.Extension("STARTTLS"); ok {
			if tlsErr := cl.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); tlsErr != nil {
				return fmt.Errorf("smtp starttls: %w", tlsErr)
			}
		}
	}
	if strings.TrimSpace(c.cfg.Username) != "" {
		auth := smtp.PlainAuth("", c.cfg.Username, c.cfg.Password, host)
		if authErr := cl.Auth(auth); authErr != nil {
			return fmt.Errorf("smtp auth: %w", authErr)
		}
	}
	if mailErr := cl.Mail(cleanFrom); mailErr != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", mailErr)
	}
	if rcptErr := cl.Rcpt(cleanTo); rcptErr != nil {
		return fmt.Errorf("smtp RCPT TO: %w", rcptErr)
	}
	wc, err := cl.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}
	if _, writeErr := wc.Write([]byte(msg)); writeErr != nil {
		_ = wc.Close()
		return fmt.Errorf("smtp write body: %w", writeErr)
	}
	if closeErr := wc.Close(); closeErr != nil {
		return fmt.Errorf("smtp close data: %w", closeErr)
	}
	if quitErr := cl.Quit(); quitErr != nil {
		return fmt.Errorf("smtp QUIT: %w", quitErr)
	}
	return nil
}

func sanitizeHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}
