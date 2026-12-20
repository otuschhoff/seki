package TimeAccess

import "testing"

func TestADUserIndexMatch(t *testing.T) {
	t.Parallel()

	idx := buildADUserIndex([]adUser{
		{
			SAMAccountName: "JDoe",
			Mail:           "john.doe@example.com",
			UPN:            "jdoe@example.com",
			ProxyEmails:    []string{"SMTP:john.doe@example.com", "smtp:j.doe@legacy.example.com"},
			GivenName:      "John",
			Surname:        "Doe",
			EmployeeNumber: "001042",
		},
		{
			SAMAccountName: "asmith1",
			Mail:           "alex.smith1@example.com",
			GivenName:      "Alex",
			Surname:        "Smith",
		},
		{
			SAMAccountName: "asmith2",
			Mail:           "alex.smith2@example.com",
			GivenName:      "Alex",
			Surname:        "Smith",
		},
		{
			SAMAccountName: "mmeier",
			Mail:           "maria.meier@example.com",
			GivenName:      "Maria",
			Surname:        "Meier",
			EmployeeID:     "5555",
		},
	})

	cases := []struct {
		name  string
		entry BadgeDirectoryEntry
		want  string
	}{
		{
			name:  "match by direct sAMAccountName login",
			entry: BadgeDirectoryEntry{LoginName: "JDOE"},
			want:  "jdoe",
		},
		{
			name:  "match by DOMAIN backslash login",
			entry: BadgeDirectoryEntry{LoginName: `EXAMPLE\jdoe`},
			want:  "jdoe",
		},
		{
			name:  "match by primary email",
			entry: BadgeDirectoryEntry{Email: "John.Doe@Example.com"},
			want:  "jdoe",
		},
		{
			name:  "match by proxy smtp email",
			entry: BadgeDirectoryEntry{Email: "j.doe@legacy.example.com"},
			want:  "jdoe",
		},
		{
			name:  "match by employeeNumber stripping leading zeros",
			entry: BadgeDirectoryEntry{EmployeeNo: 1042},
			want:  "jdoe",
		},
		{
			name:  "match by employeeID",
			entry: BadgeDirectoryEntry{EmployeeNo: 5555},
			want:  "mmeier",
		},
		{
			name:  "match by unambiguous givenName and surname",
			entry: BadgeDirectoryEntry{FirstName: "Maria", DisplayName: "Meier"},
			want:  "mmeier",
		},
		{
			name:  "ambiguous full name returns empty",
			entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith"},
			want:  "",
		},
		{
			name:  "ambiguous full name resolved by email",
			entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith", Email: "alex.smith2@example.com"},
			want:  "asmith2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := idx.Match(tc.entry); got != tc.want {
				t.Fatalf("Match(%+v) = %q, want %q", tc.entry, got, tc.want)
			}
		})
	}
}
