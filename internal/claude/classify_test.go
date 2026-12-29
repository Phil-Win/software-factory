package claude

import "testing"

// R1, R2: Classify puts a failed run's text into one of five kinds. Phrases are synthetic; those not
// seen first-hand in the tool's output are marked assumed.
func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       Kind
		assumed    bool
	}{
		// usage limit (known)
		{"limit", "Claude AI usage limit reached", KindLimit, false},
		{"limit in an error", "claude run ended with an error (subtype success): Claude AI usage limit reached|1766000000", KindLimit, false},
		{"5-hour limit", "You've hit your 5-hour limit · resets 3:10pm (UTC)", KindLimit, false},
		// sign-in (known)
		{"login", "Please run /login", KindSignIn, false},
		{"token expired", "OAuth token has expired", KindSignIn, false},
		{"not logged in", "Not logged in · Please run /login", KindSignIn, false},
		{"authentication error", `API Error: 401 {"type":"error","error":{"type":"authentication_error"}}`, KindSignIn, false},
		{"login, any case", "PLEASE RUN /LOGIN", KindSignIn, false},
		// sign-in (assumed)
		{"token revoked", "OAuth token has been revoked", KindSignIn, true},
		// plan ended (all assumed)
		{"subscription ended", "Your subscription has ended", KindPlan, true},
		{"subscription expired", "subscription expired", KindPlan, true},
		{"subscription cancelled", "subscription has been cancelled", KindPlan, true},
		{"no active subscription", "No active subscription", KindPlan, true},
		{"plan ended", "Your plan has ended", KindPlan, true},
		{"credit balance", "Credit balance is too low", KindPlan, true},
		// outage (known)
		{"overloaded", `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, KindOutage, false},
		{"overloaded word", "The service is overloaded", KindOutage, false},
		{"5xx", "API Error: 503 upstream", KindOutage, false},
		{"api_error", `API Error: 500 {"type":"error","error":{"type":"api_error","message":"Internal"}}`, KindOutage, false},
		// outage (assumed)
		{"internal server error", "Internal server error", KindOutage, true},
		{"service unavailable", "Service Unavailable", KindOutage, true},
		{"connection error", "API Error: Connection error.", KindOutage, true},
		// order: a 401 is a sign-in failure and a 500 an outage; a limit wins over a sign-in message
		{"401 is sign-in not outage", `API Error: 401 {"error":{"type":"authentication_error"}}`, KindSignIn, false},
		{"limit wins over login", "Claude AI usage limit reached\nPlease run /login", KindLimit, false},
		// other (R2)
		{"empty", "", KindOther, false},
		{"unknown", "claude: exit status 1: something else", KindOther, false},
		{"rate limit 429", `API Error: 429 {"type":"rate_limit_error"}`, KindOther, false},
		{"pay-per-use key is not a hold", "Invalid API key", KindOther, false},
		{"model refused", "I can't help with that", KindOther, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.text); got != tc.want {
				t.Fatalf("Classify(%q) = %q, want %q (assumed wording: %t)", tc.text, got, tc.want, tc.assumed)
			}
		})
	}
	if KindOther != "" || KindLimit == KindSignIn || KindPlan == KindOutage {
		t.Fatal("kinds must be distinct, with other the zero value")
	}
}

// R11: the wording claude --resume gives for a session that isn't there.
func TestSessionMissing(t *testing.T) {
	for text, want := range map[string]bool{
		"No conversation found with session ID: 1234-abcd":                true,
		"claude: exit status 1: No conversation found with session ID: x": true,
		"no conversation found with session id: x":                        true,
		"Please run /login":                     false,
		"":                                      false,
		"claude: exit status 1: something else": false,
	} {
		if got := SessionMissing(text); got != want {
			t.Errorf("SessionMissing(%q) = %t, want %t", text, got, want)
		}
	}
}
