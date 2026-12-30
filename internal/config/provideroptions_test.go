package config

import (
	"strings"
	"testing"
)

// R8: account_label validation, with the setting named in each error and the label never echoed.
func TestProviderOptionsAccountLabel(t *testing.T) {
	for _, tc := range []struct {
		name, extra, want string // want "" = loads
	}{
		{"short label", "provider_options:\n  claude: {account_label: A}\n", ""},
		{"digits, space, dash, underscore", "provider_options:\n  claude: {account_label: \"Lab 2-b_x\"}\n", ""},
		{"exactly 16 characters", "provider_options:\n  claude: {account_label: abcdefghijklmnop}\n", ""},
		{"empty label", "provider_options:\n  claude: {account_label: \"\"}\n", ""},
		{"blank label", "provider_options:\n  claude: {account_label: \"   \"}\n", ""},
		{"options without a label", "provider_options:\n  claude: {}\n", ""},
		{"on provider from providers", "providers: [other]\nprovider_options:\n  other: {account_label: B}\n", ""},
		{"e-mail address", "provider_options:\n  claude: {account_label: a@b.c}\n", "provider_options"},
		{"17 characters", "provider_options:\n  claude: {account_label: abcdefghijklmnopq}\n", "provider_options"},
		{"punctuation", "provider_options:\n  claude: {account_label: \"bad!\"}\n", "provider_options"},
		{"provider not turned on", "provider_options:\n  other: {account_label: A}\n", "provider_options"},
		{"unknown provider", "provider_options:\n  ghost: {account_label: A}\n", "provider_options"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadWith(t, tc.extra)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("want it to load, got %v", err)
				}
				if c.ProviderOn("claude") && strings.Contains(tc.extra, "claude: {account_label: A}") && c.AccountLabel("claude") != "A" {
					t.Errorf("label %q", c.AccountLabel("claude"))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want an error naming %q, got %v", tc.want, err)
			}
			for _, secret := range []string{"a@b.c", "abcdefghijklmnopq", "bad!"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error echoes the label: %v", err)
				}
			}
		})
	}
}

// R8: unset means no label, for any provider name.
func TestAccountLabelUnset(t *testing.T) {
	c, err := loadWith(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.AccountLabel("claude") != "" || c.AccountLabel("other") != "" {
		t.Errorf("labels %q %q", c.AccountLabel("claude"), c.AccountLabel("other"))
	}
	c, err = loadWith(t, "provider_options:\n  claude: {account_label: \"  A  \"}\n")
	if err != nil || c.AccountLabel("claude") != "A" {
		t.Fatalf("trimmed label: %q %v", c.AccountLabel("claude"), err)
	}
}

// R12: a settings file with no provider_options loads as before and the digests have no such key;
// with the setting, the digest appears.
func TestProviderOptionsDigestOnlyWhenSet(t *testing.T) {
	w := wantDigests(t)
	plain, err := Digests(writeCopy(t, func(s string) string { return s }))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plain["provider_options"]; ok {
		t.Error("provider_options digest present without the setting")
	}
	with, err := Digests(writeCopy(t, func(s string) string { return s + "provider_options:\n  claude: {account_label: A}\n" }))
	if err != nil {
		t.Fatal(err)
	}
	if with["provider_options"] == "" {
		t.Error("provider_options digest missing when set")
	}
	for k, v := range w.Settings {
		if with[k] != v {
			t.Errorf("%s changed: %q", k, with[k])
		}
	}
}
