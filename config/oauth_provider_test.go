package config

import "testing"

func TestOAuthProviderFor(t *testing.T) {
	for _, tc := range []struct {
		acct Account
		want string
	}{
		{Account{Protocol: "graph", ServiceProvider: "outlook"}, "outlook-graph"},
		{Account{ServiceProvider: "outlook"}, "outlook"},
		{Account{Protocol: "imap", ServiceProvider: "outlook"}, "outlook"},
		{Account{ServiceProvider: "gmail"}, "gmail"},
	} {
		if got := OAuthProviderFor(&tc.acct); got != tc.want {
			t.Errorf("OAuthProviderFor(%+v) = %q, want %q", tc.acct, got, tc.want)
		}
	}
}
