package TimeAccess

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-ldap/ldap/v3"
	"github.com/microsoft/go-mssqldb/msdsn"
	krbclient "github.com/otuschhoff/gokrb5/v9/client"
	"github.com/otuschhoff/gokrb5/v9/crypto"
	"github.com/otuschhoff/gokrb5/v9/gssapi"
	"github.com/otuschhoff/gokrb5/v9/iana/keyusage"
	"github.com/otuschhoff/gokrb5/v9/messages"
	"github.com/otuschhoff/gokrb5/v9/spnego"
	krbtypes "github.com/otuschhoff/gokrb5/v9/types"
)

const (
	adLookupTimeout        = 8 * time.Second
	adDialTimeout          = 3 * time.Second
	adCacheTTL             = 5 * time.Minute
	adNegativeCacheBackoff = 30 * time.Second
	adSearchPageSize       = 500
	adPortLDAPS            = "636"
	adPortLDAP             = "389"
	gssFlagAcceptorSubkey  = 0b100
	saslSecurityLayerLen   = 4
	smtpProxyPrefix        = "smtp:"
)

// adUser holds the subset of Active Directory attributes needed to correlate
// TimeAccess dbo.PERSONAL/dbo.WEBBENUTZER records to an AD sAMAccountName.
type adUser struct {
	SAMAccountName string
	Mail           string
	UPN            string
	ProxyEmails    []string
	GivenName      string
	Surname        string
	EmployeeNumber string
	EmployeeID     string
}

type adUserIndex struct {
	bySAM        map[string]string // lower(sAMAccountName) -> sAMAccountName
	byEmail      map[string]string // lower(mail/UPN/smtp proxy) -> sAMAccountName ("" if ambiguous)
	byUPNPrefix  map[string]string // lower(upn local-part) -> sAMAccountName ("" if ambiguous)
	byEmployeeID map[string]string // trimmed employeeNumber/employeeID -> sAMAccountName ("" if ambiguous)
	byFullName   map[string]string // lower(givenName)+"\x00"+lower(sn) -> sAMAccountName ("" if ambiguous)
}

func putUniqueADMapping(m map[string]string, key, sam string) {
	if key == "" || sam == "" {
		return
	}
	if prev, exists := m[key]; !exists {
		m[key] = sam
	} else if !strings.EqualFold(prev, sam) {
		m[key] = "" // mark ambiguous so we never misattribute a user
	}
}

func indexEmployeeKey(m map[string]string, raw, sam string) {
	emp := strings.TrimSpace(raw)
	if emp == "" {
		return
	}
	putUniqueADMapping(m, emp, sam)
	if trimmed := strings.TrimLeft(emp, "0"); trimmed != "" && trimmed != emp {
		putUniqueADMapping(m, trimmed, sam)
	}
}

func (idx *adUserIndex) addUser(u adUser) {
	sam := strings.ToLower(strings.TrimSpace(u.SAMAccountName))
	if sam == "" {
		return
	}
	idx.bySAM[sam] = sam

	if mail := strings.ToLower(strings.TrimSpace(u.Mail)); mail != "" {
		putUniqueADMapping(idx.byEmail, mail, sam)
	}
	if upn := strings.ToLower(strings.TrimSpace(u.UPN)); upn != "" {
		putUniqueADMapping(idx.byEmail, upn, sam)
		if local, _, ok := strings.Cut(upn, "@"); ok && local != "" {
			putUniqueADMapping(idx.byUPNPrefix, local, sam)
		}
	}
	for _, proxy := range u.ProxyEmails {
		addr := strings.TrimSpace(proxy)
		if len(addr) > len(smtpProxyPrefix) && strings.EqualFold(addr[:len(smtpProxyPrefix)], smtpProxyPrefix) {
			if clean := strings.ToLower(strings.TrimSpace(addr[len(smtpProxyPrefix):])); clean != "" {
				putUniqueADMapping(idx.byEmail, clean, sam)
			}
		}
	}
	indexEmployeeKey(idx.byEmployeeID, u.EmployeeNumber, sam)
	indexEmployeeKey(idx.byEmployeeID, u.EmployeeID, sam)
	fn := strings.ToLower(strings.TrimSpace(u.GivenName))
	sn := strings.ToLower(strings.TrimSpace(u.Surname))
	if fn != "" && sn != "" {
		putUniqueADMapping(idx.byFullName, fn+"\x00"+sn, sam)
	}
}

func buildADUserIndex(users []adUser) *adUserIndex {
	idx := &adUserIndex{
		bySAM:        make(map[string]string, len(users)),
		byEmail:      make(map[string]string, len(users)*2),
		byUPNPrefix:  make(map[string]string, len(users)),
		byEmployeeID: make(map[string]string, len(users)),
		byFullName:   make(map[string]string, len(users)),
	}
	for _, u := range users {
		idx.addUser(u)
	}
	return idx
}

func (idx *adUserIndex) matchLogin(raw string) string {
	login := strings.ToLower(strings.TrimSpace(raw))
	if login == "" {
		return ""
	}
	// Strip optional DOMAIN\ prefix if present.
	if _, user, ok := strings.Cut(login, `\`); ok && user != "" {
		login = user
	}
	if sam := idx.bySAM[login]; sam != "" {
		return sam
	}
	if sam := idx.byEmail[login]; sam != "" {
		return sam
	}
	return idx.byUPNPrefix[login]
}

// Match resolves the most specific unambiguous AD sAMAccountName for e.
func (idx *adUserIndex) Match(e BadgeDirectoryEntry) string {
	if idx == nil {
		return ""
	}
	// 1. Direct login match (WBNAME -> sAMAccountName, UPN, or UPN local-part).
	if sam := idx.matchLogin(e.LoginName); sam != "" {
		return sam
	}
	// 2. Email match (PEMAIL -> mail, userPrincipalName, or proxyAddresses smtp:).
	if email := strings.ToLower(strings.TrimSpace(e.Email)); email != "" {
		if sam := idx.byEmail[email]; sam != "" {
			return sam
		}
	}
	// 3. Employee number match (PENR -> employeeNumber / employeeID) when unambiguous.
	if e.EmployeeNo > 0 {
		if sam := idx.byEmployeeID[strconv.Itoa(e.EmployeeNo)]; sam != "" {
			return sam
		}
	}
	// 4. Exact (FirstName, DisplayName) -> (givenName, sn) when unambiguous.
	fn := strings.ToLower(strings.TrimSpace(e.FirstName))
	sn := strings.ToLower(strings.TrimSpace(e.DisplayName))
	if fn != "" && sn != "" {
		return idx.byFullName[fn+"\x00"+sn]
	}
	return ""
}

type adDirectoryCache struct {
	login   *krb5V9Login
	fetchFn func(ctx context.Context, login *krb5V9Login) ([]adUser, error)

	mu        sync.Mutex
	index     *adUserIndex
	expiresAt time.Time
	inFlight  chan struct{}
}

func inferADDomain(cfg msdsn.Config) string {
	if rlm := strings.TrimSpace(cfg.Parameters[krb5ParamRealm]); rlm != "" {
		return strings.ToLower(rlm)
	}
	if _, domain, ok := strings.Cut(strings.TrimSpace(cfg.Host), "."); ok && strings.Contains(domain, ".") {
		return strings.ToLower(strings.TrimSuffix(domain, "."))
	}
	if dom := strings.TrimSpace(os.Getenv("USERDNSDOMAIN")); dom != "" {
		return strings.ToLower(strings.TrimSuffix(dom, "."))
	}
	return ""
}

func newADDirectoryCacheFromDSN(dsn string) *adDirectoryCache {
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil
	}
	auth := strings.ToLower(strings.TrimSpace(cfg.Parameters["authenticator"]))
	switch {
	case auth == "krb5":
		login, err := parseKrb5V9Login(cfg)
		if err != nil {
			return nil
		}
		return &adDirectoryCache{
			login:   login,
			fetchFn: fetchADUsersKrb5,
		}
	case adLookupSupportsSSPI() && (auth == "winsspi" || (auth == "" && cfg.User == "" && cfg.Password == "")):
		domain := inferADDomain(cfg)
		if domain == "" {
			return nil
		}
		return &adDirectoryCache{
			login:   &krb5V9Login{realm: strings.ToUpper(domain)},
			fetchFn: fetchADUsersSSPI,
		}
	default:
		return nil
	}
}

func (c *adDirectoryCache) getIndex(ctx context.Context) *adUserIndex {
	if c == nil || c.login == nil {
		return nil
	}
	for {
		now := time.Now()
		c.mu.Lock()
		if now.Before(c.expiresAt) {
			idx := c.index
			c.mu.Unlock()
			return idx
		}
		if waitCh := c.inFlight; waitCh != nil {
			c.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				c.mu.Lock()
				idx := c.index
				c.mu.Unlock()
				return idx
			}
		}
		done := make(chan struct{})
		c.inFlight = done
		fetchFn := c.fetchFn
		if fetchFn == nil {
			fetchFn = fetchADUsersKrb5
		}
		c.mu.Unlock()

		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), adLookupTimeout)
		users, err := c.safeFetch(fetchCtx, fetchFn)
		cancel()

		c.mu.Lock()
		if err != nil {
			// Negative-cache briefly so unreachable AD does not repeatedly stall CLI/API calls.
			c.expiresAt = time.Now().Add(adNegativeCacheBackoff)
		} else {
			c.index = buildADUserIndex(users)
			c.expiresAt = time.Now().Add(adCacheTTL)
		}
		idx := c.index
		c.inFlight = nil
		close(done)
		c.mu.Unlock()
		return idx
	}
}

func (c *adDirectoryCache) safeFetch(ctx context.Context, fn func(context.Context, *krb5V9Login) ([]adUser, error)) ([]adUser, error) {
	var (
		users []adUser
		err   error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				users = nil
				err = fmt.Errorf("ad ldap lookup panic: %v", r)
			}
		}()
		users, err = fn(ctx, c.login)
	}()
	return users, err
}

// krb5LDAPClient implements ldap.GSSAPIClient using github.com/otuschhoff/gokrb5/v9.
type krb5LDAPClient struct {
	cl     *krbclient.Client
	ekey   krbtypes.EncryptionKey
	subkey krbtypes.EncryptionKey
}

var _ ldap.GSSAPIClient = (*krb5LDAPClient)(nil)

func (c *krb5LDAPClient) DeleteSecContext() error {
	c.ekey = krbtypes.EncryptionKey{}
	c.subkey = krbtypes.EncryptionKey{}
	return nil
}

func (c *krb5LDAPClient) InitSecContext(target string, input []byte) ([]byte, bool, error) {
	return c.InitSecContextWithOptions(target, input, nil)
}

func (c *krb5LDAPClient) InitSecContextWithOptions(target string, input []byte, apOptions []int) ([]byte, bool, error) {
	gssFlags := []int{gssapi.ContextFlagInteg, gssapi.ContextFlagConf, gssapi.ContextFlagMutual}
	if input == nil {
		tkt, ekey, err := c.cl.GetServiceTicket(target)
		if err != nil {
			return nil, false, fmt.Errorf("get krb5 service ticket %q: %w", target, err)
		}
		c.ekey = ekey
		token, err := spnego.NewKRB5TokenAPREQ(c.cl, tkt, ekey, gssFlags, apOptions)
		if err != nil {
			return nil, false, fmt.Errorf("build krb5 AP-REQ: %w", err)
		}
		out, err := token.Marshal()
		if err != nil {
			return nil, false, fmt.Errorf("marshal krb5 AP-REQ: %w", err)
		}
		return out, true, nil
	}

	var token spnego.KRB5Token
	if err := token.Unmarshal(input); err != nil {
		return nil, false, fmt.Errorf("unmarshal krb5 server token: %w", err)
	}
	if token.IsKRBError() {
		return nil, true, token.KRBError
	}
	completed := false
	if token.IsAPRep() {
		completed = true
		encpart, err := crypto.DecryptEncPart(token.APRep.EncPart, c.ekey, keyusage.AP_REP_ENCPART)
		if err != nil {
			return nil, false, fmt.Errorf("decrypt krb5 AP-REP: %w", err)
		}
		var part messages.EncAPRepPart
		if err := part.Unmarshal(encpart); err != nil {
			return nil, false, fmt.Errorf("unmarshal krb5 AP-REP part: %w", err)
		}
		c.subkey = part.Subkey
	}
	return []byte{}, !completed, nil
}

func (c *krb5LDAPClient) NegotiateSaslAuth(input []byte, authzid string) ([]byte, error) {
	var wt gssapi.WrapToken
	if err := wt.Unmarshal(input, true); err != nil {
		return nil, fmt.Errorf("unmarshal SASL GSSAPI wrap token: %w", err)
	}
	key := c.ekey
	if wt.Flags&gssFlagAcceptorSubkey != 0 {
		key = c.subkey
	}
	if _, err := wt.Verify(key, keyusage.GSSAPI_ACCEPTOR_SEAL); err != nil {
		return nil, fmt.Errorf("verify SASL GSSAPI wrap token: %w", err)
	}
	if len(wt.Payload) != saslSecurityLayerLen {
		return nil, errors.New("ad ldap: unexpected SASL GSSAPI server wrap payload length")
	}
	// Request no SASL security layer (transport confidentiality is provided by LDAPS/StartTLS).
	payload := make([]byte, saslSecurityLayerLen+len(authzid))
	copy(payload[saslSecurityLayerLen:], authzid)

	etype, err := crypto.GetEtype(key.KeyType)
	if err != nil {
		return nil, fmt.Errorf("resolve krb5 etype %d: %w", key.KeyType, err)
	}
	const bitsPerByte = 8
	ecBytes := etype.GetHMACBitLength() / bitsPerByte
	if ecBytes < 0 || ecBytes > math.MaxUint16 {
		return nil, fmt.Errorf("ad ldap: unexpected HMAC byte length %d", ecBytes)
	}
	resp := &gssapi.WrapToken{
		Flags:     gssFlagAcceptorSubkey,
		EC:        uint16(ecBytes),
		SndSeqNum: 1,
		Payload:   payload,
	}
	if err = resp.SetCheckSum(key, keyusage.GSSAPI_INITIATOR_SEAL); err != nil {
		return nil, fmt.Errorf("sign SASL GSSAPI wrap token: %w", err)
	}
	out, err := resp.Marshal()
	if err != nil {
		return nil, fmt.Errorf("marshal SASL GSSAPI wrap token: %w", err)
	}
	return out, nil
}

func fetchADUsersKrb5(ctx context.Context, login *krb5V9Login) ([]adUser, error) {
	krbCfg, err := loadKrb5V9Config(login)
	if err != nil {
		return nil, err
	}
	realm := login.realm
	if realm == "" {
		realm = krbCfg.LibDefaults.DefaultRealm
	}
	if realm == "" {
		return nil, errors.New("ad ldap: kerberos realm is empty")
	}

	cl, err := buildKrb5V9Client(login, krbCfg)
	if err != nil {
		return nil, err
	}
	defer cl.Destroy()
	if err = cl.Login(); err != nil {
		return nil, fmt.Errorf("ad ldap krb5 login: %w", err)
	}

	return queryADControllers(ctx, strings.ToLower(realm), func(conn *ldap.Conn, host string) error {
		gssClient := &krb5LDAPClient{cl: cl}
		if err := conn.GSSAPIBind(gssClient, "ldap/"+host, ""); err != nil {
			return fmt.Errorf("ad ldap GSSAPI bind %s: %w", host, err)
		}
		return nil
	})
}

func queryADControllers(ctx context.Context, domain string, bindFn func(*ldap.Conn, string) error) ([]adUser, error) {
	dcs, err := discoverADControllers(ctx, domain)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, dc := range dcs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		users, derr := queryADController(ctx, dc, bindFn)
		if derr == nil {
			return users, nil
		}
		lastErr = derr
	}
	if lastErr == nil {
		lastErr = errors.New("ad ldap: no domain controllers available")
	}
	return nil, lastErr
}

func discoverADControllers(ctx context.Context, domain string) ([]string, error) {
	dnsCtx, cancel := context.WithTimeout(ctx, krb5DNSTimeout)
	defer cancel()
	_, srvs, err := net.DefaultResolver.LookupSRV(dnsCtx, "ldap", "tcp", domain)
	if err != nil {
		return nil, fmt.Errorf("lookup AD SRV _ldap._tcp.%s: %w", domain, err)
	}
	hosts := make([]string, 0, len(srvs))
	seen := make(map[string]struct{}, len(srvs))
	for _, srv := range srvs {
		h := strings.TrimSuffix(strings.TrimSpace(srv.Target), ".")
		if h == "" {
			continue
		}
		low := strings.ToLower(h)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		hosts = append(hosts, h)
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("no AD domain controllers found for %s", domain)
	}
	return hosts, nil
}

func queryADController(ctx context.Context, host string, bindFn func(*ldap.Conn, string) error) ([]adUser, error) {
	conn, err := dialADLDAP(ctx, host)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		conn.SetTimeout(max(time.Until(deadline), time.Second))
	}

	if err = bindFn(conn, host); err != nil {
		return nil, err
	}

	// Read defaultNamingContext from RootDSE.
	rootRes, err := conn.Search(ldap.NewSearchRequest(
		"",
		ldap.ScopeBaseObject,
		ldap.NeverDerefAliases,
		1,
		int(adLookupTimeout/time.Second),
		false,
		"(objectClass=*)",
		[]string{"defaultNamingContext"},
		nil,
	))
	if err != nil || len(rootRes.Entries) == 0 {
		return nil, fmt.Errorf("ad ldap RootDSE %s: %w", host, err)
	}
	baseDN := strings.TrimSpace(rootRes.Entries[0].GetAttributeValue("defaultNamingContext"))
	if baseDN == "" {
		return nil, fmt.Errorf("ad ldap %s: empty defaultNamingContext", host)
	}

	res, err := conn.SearchWithPaging(ldap.NewSearchRequest(
		baseDN,
		ldap.ScopeWholeSubtree,
		ldap.NeverDerefAliases,
		0,
		int(adLookupTimeout/time.Second),
		false,
		"(&(objectCategory=person)(objectClass=user)(sAMAccountName=*))",
		[]string{
			"sAMAccountName",
			"mail",
			"userPrincipalName",
			"proxyAddresses",
			"givenName",
			"sn",
			"employeeNumber",
			"employeeID",
		},
		nil,
	), adSearchPageSize)
	if err != nil {
		return nil, fmt.Errorf("ad ldap user search %s: %w", host, err)
	}

	users := make([]adUser, 0, len(res.Entries))
	for _, entry := range res.Entries {
		users = append(users, adUser{
			SAMAccountName: entry.GetAttributeValue("sAMAccountName"),
			Mail:           entry.GetAttributeValue("mail"),
			UPN:            entry.GetAttributeValue("userPrincipalName"),
			ProxyEmails:    entry.GetAttributeValues("proxyAddresses"),
			GivenName:      entry.GetAttributeValue("givenName"),
			Surname:        entry.GetAttributeValue("sn"),
			EmployeeNumber: entry.GetAttributeValue("employeeNumber"),
			EmployeeID:     entry.GetAttributeValue("employeeID"),
		})
	}
	return users, nil
}

func dialADLDAP(ctx context.Context, host string) (*ldap.Conn, error) {
	dialer := &net.Dialer{Timeout: adDialTimeout}
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	// Prefer LDAPS (:636) with system CA verification; fall back to LDAP (:389) + StartTLS.
	if rawConn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, adPortLDAPS)); err == nil {
		tlsConn := tls.Client(rawConn, tlsCfg)
		if herr := tlsConn.HandshakeContext(ctx); herr == nil {
			lconn := ldap.NewConn(tlsConn, true)
			lconn.Start()
			return lconn, nil
		}
		_ = rawConn.Close()
	}

	rawConn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, adPortLDAP))
	if err != nil {
		return nil, fmt.Errorf("dial AD %s: %w", host, err)
	}
	lconn := ldap.NewConn(rawConn, false)
	lconn.Start()
	if err := lconn.StartTLS(tlsCfg); err != nil {
		_ = lconn.Close()
		return nil, fmt.Errorf("StartTLS AD %s: %w", host, err)
	}
	return lconn, nil
}
