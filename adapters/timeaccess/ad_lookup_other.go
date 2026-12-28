//go:build !windows

package TimeAccess

import (
	"context"
	"errors"
)

func adLookupSupportsSSPI() bool { return false }

func fetchADUsersSSPI(context.Context, *krb5V9Login) ([]adUser, error) {
	return nil, errors.New("ad ldap sspi: only supported on Windows")
}
