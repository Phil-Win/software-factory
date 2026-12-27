package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One check page, R12: owner_accounts is a new optional setting. Absent or empty: no page press is ever applied.
// Made-up addresses only.

func loadOwners(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.yaml")
	os.WriteFile(p, []byte(strings.Replace(stepBase, "%s", extra, 1)), 0o644)
	return Load(p)
}

func TestOwnerAccountsAbsentMeansNobody(t *testing.T) {
	c, err := loadOwners(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.OwnerAccounts) != 0 || c.IsOwnerAccount("owner@example.com") || c.IsOwnerAccount("") {
		t.Fatalf("absent setting: %v", c.OwnerAccounts)
	}
	c, err = loadOwners(t, "owner_accounts: []\n")
	if err != nil || c.IsOwnerAccount("owner@example.com") {
		t.Fatalf("empty setting: %v %v", c, err)
	}
}

func TestOwnerAccountsAreMatchedExactlyIgnoringCaseAndSpaces(t *testing.T) {
	c, err := loadOwners(t, "owner_accounts: [Owner@Example.com, second@example.com]\n")
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]bool{
		"owner@example.com": true, "OWNER@EXAMPLE.COM": true, "  second@example.com ": true,
		"other@example.com": false, "owner@example.com.evil.test": false, "wner@example.com": false, "": false, "   ": false, "example.com": false,
	} {
		if got := c.IsOwnerAccount(in); got != want {
			t.Errorf("IsOwnerAccount(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestOwnerAccountsMustLookLikeAddresses(t *testing.T) {
	for name, extra := range map[string]string{
		"empty entry":    "owner_accounts: ['']\n",
		"no at sign":     "owner_accounts: [owner.example.com]\n",
		"two at signs":   "owner_accounts: [a@b@example.com]\n",
		"has a space":    "owner_accounts: ['a b@example.com']\n",
		"has a newline":  "owner_accounts: [\"a@example.com\\nb@example.com\"]\n",
		"one bad of two": "owner_accounts: [owner@example.com, nonsense]\n",
	} {
		if _, err := loadOwners(t, extra); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestOwnerAccountsDoNotChangeOtherSettings(t *testing.T) {
	c, err := loadOwners(t, "owner_accounts: [owner@example.com]\n")
	if err != nil || c.Suite != "x" || len(c.Owners) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
}
