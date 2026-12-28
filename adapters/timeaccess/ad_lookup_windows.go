//go:build windows

package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/alexbrainman/sspi"
	"github.com/alexbrainman/sspi/kerberos"
	"github.com/go-ldap/ldap/v3"
)

const (
	// kerbWrapNoEncrypt is Win32 SECQOP_WRAP_NO_ENCRYPT: signs/verifies RFC 4752
	// SASL security-layer negotiation tokens without double-encrypting over LDAPS.
	kerbWrapNoEncrypt   = 0x80000001
	saslNoSecurityLayer = 0x01
)

func adLookupSupportsSSPI() bool { return true }

type sspiLDAPClient struct {
	creds *sspi.Credentials
	ctx   *kerberos.ClientContext
}

var _ ldap.GSSAPIClient = (*sspiLDAPClient)(nil)

func (c *sspiLDAPClient) close() {
	if c.ctx != nil {
		_ = c.ctx.Release()
		c.ctx = nil
	}
	if c.creds != nil {
		_ = c.creds.Release()
		c.creds = nil
	}
}

func (c *sspiLDAPClient) DeleteSecContext() error {
	if c.ctx == nil {
		return nil
	}
	err := c.ctx.Release()
	c.ctx = nil
	return err
}

func (c *sspiLDAPClient) InitSecContext(target string, token []byte) ([]byte, bool, error) {
	return c.InitSecContextWithOptions(target, token, nil)
}

func (c *sspiLDAPClient) InitSecContextWithOptions(target string, token []byte, _ []int) ([]byte, bool, error) {
	const flags = uint32(sspi.ISC_REQ_INTEGRITY | sspi.ISC_REQ_CONFIDENTIALITY | sspi.ISC_REQ_MUTUAL_AUTH)
	if token == nil {
		kctx, completed, out, err := kerberos.NewClientContextWithFlags(c.creds, target, flags)
		if err != nil {
			return nil, false, fmt.Errorf("sspi init context for %q: %w", target, err)
		}
		c.ctx = kctx
		return out, !completed, nil
	}
	if c.ctx == nil {
		return nil, false, errors.New("sspi context not initialized")
	}
	completed, out, err := c.ctx.Update(token)
	if err != nil {
		return nil, false, fmt.Errorf("sspi update context: %w", err)
	}
	if err := c.ctx.VerifyFlags(); err != nil {
		return nil, false, fmt.Errorf("sspi verify flags: %w", err)
	}
	return out, !completed, nil
}

func (c *sspiLDAPClient) NegotiateSaslAuth(token []byte, authzid string) ([]byte, error) {
	if c.ctx == nil {
		return nil, errors.New("sspi context not initialized")
	}
	qop, payload, err := c.ctx.DecryptMessage(token, 0)
	if err != nil {
		return nil, fmt.Errorf("sspi decrypt SASL token: %w", err)
	}
	if qop&kerbWrapNoEncrypt == 0 || len(payload) != saslSecurityLayerLen {
		return nil, fmt.Errorf("sspi unexpected SASL server token (qop=0x%x len=%d)", qop, len(payload))
	}
	if payload[0]&saslNoSecurityLayer == 0 {
		return nil, errors.New("sspi AD server does not offer SASL no-security-layer over LDAPS")
	}
	// Request no additional SASL security layer over TLS (first byte 0x01, max buf 0).
	resp := make([]byte, saslSecurityLayerLen+len(authzid))
	resp[0] = saslNoSecurityLayer
	copy(resp[saslSecurityLayerLen:], authzid)
	out, err := c.ctx.EncryptMessage(resp, kerbWrapNoEncrypt, 0)
	if err != nil {
		return nil, fmt.Errorf("sspi encrypt SASL response: %w", err)
	}
	return out, nil
}

func fetchADUsersSSPI(ctx context.Context, login *krb5V9Login) ([]adUser, error) {
	domain := strings.ToLower(strings.TrimSpace(login.realm))
	if domain == "" {
		return nil, errors.New("ad ldap sspi: domain is empty")
	}
	creds, err := kerberos.AcquireCurrentUserCredentials()
	if err != nil {
		return nil, fmt.Errorf("ad ldap sspi acquire current user credentials: %w", err)
	}
	client := &sspiLDAPClient{creds: creds}
	defer client.close()

	return queryADControllers(ctx, domain, func(conn *ldap.Conn, host string) error {
		if err := conn.GSSAPIBind(client, "ldap/"+host, ""); err != nil {
			_ = client.DeleteSecContext()
			return fmt.Errorf("ad ldap SSPI GSSAPI bind %s: %w", host, err)
		}
		return nil
	})
}
