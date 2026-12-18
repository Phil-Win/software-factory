package factory

import "testing"

// R1, R3, R4: the business analyst's prompt, with and without a session.
func TestBAPrompt(t *testing.T) {
	const tail = "\n\nRead the relevant code first, then either ask your questions or write the requirements."
	const orig = "Add an export\n\nCSV please."
	cases := []struct {
		name       string
		hasSession bool
		original   string
		text       string
		want       string
	}{
		// R4: with a session, as today.
		{"session, reply", true, orig, "defaults", "Phil's reply:\n\ndefaults"},
		{"session, retry", true, orig, "Retry where you left off.", "Phil's reply:\n\nRetry where you left off."},
		// R1: no session: the original request, never the retry text in its place.
		{"no session, retry", false, orig, "Retry where you left off.", "New request from Phil:\n\n" + orig + tail},
		{"no session, first run", false, orig, orig, "New request from Phil:\n\n" + orig + tail},
		{"no session, text equals original once trimmed", false, orig, "  " + orig + "\n", "New request from Phil:\n\n" + orig + tail},
		// R3: no session, Phil typed something: original first, then his reply.
		{"no session, reply", false, orig, "use the staging repo",
			"New request from Phil:\n\n" + orig + "\n\nPhil's reply:\n\nuse the staging repo" + tail},
		// No original stored (shouldn't happen): the text stands in.
		{"no original", false, "", "Add an import", "New request from Phil:\n\nAdd an import" + tail},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := baPrompt(tc.hasSession, tc.original, tc.text); got != tc.want {
				t.Fatalf("baPrompt:\n got %q\nwant %q", got, tc.want)
			}
		})
	}
}
