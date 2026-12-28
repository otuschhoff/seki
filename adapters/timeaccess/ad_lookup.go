package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/directory"
	"github.com/otuschhoff/adkit/hostinfo"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	"github.com/otuschhoff/adkit/schema"
)

const (
	adLookupTimeout        = 10 * time.Second
	adCacheTTL             = 5 * time.Minute
	adNegativeCacheBackoff = 30 * time.Second
	adSearchPageSize       = 500
	adMaxUsers             = 20000
	adMaxReadBytes         = 32 << 20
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
	login      *krb5V9Login
	domain     string
	credSource string // optional adcli.CredentialConfig.Source override ("" = adkit auto-discovery)
	fetchFn    func(ctx context.Context, login *krb5V9Login) ([]adUser, error)

	mu        sync.Mutex
	index     *adUserIndex
	expiresAt time.Time
	inFlight  chan struct{}
}

func newADDirectoryCacheFromDSN(dsn string) *adDirectoryCache {
	return newADDirectoryCacheFromDSNWithSSPI(dsn, adkrb.SSPISupported())
}

// newADDirectoryCacheFromDSNWithSSPI decides whether a go-mssqldb DSN uses AD
// integrated authentication (krb5, winsspi, or passwordless Windows SSPI) vs a
// local SQL Server login. Domain resolution and credential/SSPI auto-discovery
// are delegated to adkit (hostinfo.ResolveDomain and adcli.CredentialConfig).
func newADDirectoryCacheFromDSNWithSSPI(dsn string, sspiSupported bool) *adDirectoryCache {
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil
	}
	auth := strings.ToLower(strings.TrimSpace(cfg.Parameters["authenticator"]))
	switch {
	case auth == "krb5":
		login, lerr := parseKrb5V9Login(cfg)
		if lerr != nil {
			return nil
		}
		cache := &adDirectoryCache{
			login:  login,
			domain: login.domain,
		}
		cache.fetchFn = cache.fetchADUsersWithAdkit
		return cache
	case sspiSupported && (auth == "winsspi" || (auth == "" && cfg.User == "" && cfg.Password == "")):
		domain, derr := hostinfo.ResolveDomain(cfg.Parameters[krb5ParamRealm], cfg.Host)
		if derr != nil || domain == "" {
			return nil
		}
		var sourceOverride string
		if auth == "winsspi" {
			sourceOverride = string(adkrb.SourceSSPI)
		}
		cache := &adDirectoryCache{
			login:      &krb5V9Login{realm: strings.ToUpper(domain), domain: domain},
			domain:     domain,
			credSource: sourceOverride,
		}
		cache.fetchFn = cache.fetchADUsersWithAdkit
		return cache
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
			fetchFn = c.fetchADUsersWithAdkit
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
				err = fmt.Errorf("ad ldap lookup panic: %v\n%s", r, string(debug.Stack()))
			}
		}()
		users, err = fn(ctx, c.login)
	}()
	return users, err
}

func (c *adDirectoryCache) buildADOptions(login *krb5V9Login) (adclient.ADOptions, error) {
	domain := strings.ToLower(strings.TrimSpace(c.domain))
	if domain == "" && login != nil {
		domain = strings.ToLower(strings.TrimSpace(login.realm))
	}
	if domain == "" {
		return adclient.ADOptions{}, errors.New("ad ldap: domain could not be determined")
	}
	realm := strings.ToUpper(domain)
	if login != nil && strings.TrimSpace(login.realm) != "" {
		realm = strings.ToUpper(strings.TrimSpace(login.realm))
	}

	// Delegate credential & SSPI auto-discovery (keytab -> pkinit -> ccache ->
	// password -> Windows SSPI / non-Windows FILE ccache) directly to adkit,
	// honoring c.credSource when explicitly overridden (e.g. "sspi").
	credCfg := adcli.CredentialConfig{
		Source:        c.credSource,
		Realm:         realm,
		AllowFallback: c.credSource == "",
	}
	if login != nil && c.credSource != string(adkrb.SourceSSPI) {
		credCfg.Principal = strings.TrimSpace(login.username)
		credCfg.Keytab = login.keytabFile
		credCfg.CCache = login.credCache
		credCfg.Password = login.password
	}

	credOpts, err := credCfg.Build()
	if err != nil {
		return adclient.ADOptions{}, fmt.Errorf("ad ldap build credentials: %w", err)
	}

	adOpts, err := adcli.ClientConfig{Domain: domain}.Build(credOpts)
	if err != nil {
		return adclient.ADOptions{}, fmt.Errorf("ad ldap build client options: %w", err)
	}
	profile := adclient.DefaultReadProfile()
	profile.PageSize = adSearchPageSize
	profile.MaxEntries = adMaxUsers
	profile.MaxBytes = adMaxReadBytes
	profile.OperationTimeout = adLookupTimeout
	profile.IgnoreSearchReferences = true
	adOpts.ReadProfile = profile
	return adOpts, nil
}

func (c *adDirectoryCache) fetchADUsersWithAdkit(ctx context.Context, login *krb5V9Login) ([]adUser, error) {
	adOpts, err := c.buildADOptions(login)
	if err != nil {
		return nil, err
	}

	client, err := adclient.NewAD(adOpts)
	if err != nil {
		return nil, fmt.Errorf("ad ldap create client: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		_ = client.Close(closeCtx)
		cancel()
	}()

	return fetchADUsersFromClient(ctx, client)
}

func fetchADUsersFromClient(ctx context.Context, client *adclient.Client) ([]adUser, error) {
	// Search the targeted domain's verified defaultNamingContext (auto-resolved
	// and cached/coalesced by adkit) rather than a forest Global Catalog so
	// non-PAS attributes such as employeeNumber and employeeID are returned.
	entries, err := client.SearchUsers(ctx, directory.UserSearchOptions{
		MaxEntries: adMaxUsers,
		Attributes: []string{
			schema.AttrSAMAccountName,
			schema.AttrMail,
			schema.AttrUserPrincipalName,
			schema.AttrProxyAddresses,
			schema.AttrGivenName,
			schema.AttrSurname,
			schema.AttrEmployeeNumber,
			schema.AttrEmployeeID,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("ad ldap user search: %w", err)
	}

	users := make([]adUser, 0, len(entries))
	for _, entry := range entries {
		users = append(users, adUser{
			SAMAccountName: entry.Text(schema.AttrSAMAccountName),
			Mail:           entry.Text(schema.AttrMail),
			UPN:            entry.Text(schema.AttrUserPrincipalName),
			ProxyEmails:    entry.Texts(schema.AttrProxyAddresses),
			GivenName:      entry.Text(schema.AttrGivenName),
			Surname:        entry.Text(schema.AttrSurname),
			EmployeeNumber: entry.Text(schema.AttrEmployeeNumber),
			EmployeeID:     entry.Text(schema.AttrEmployeeID),
		})
	}
	return users, nil
}
