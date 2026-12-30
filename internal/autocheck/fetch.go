package autocheck

import (
	"context"
	"net/http"
)

// Fetch GETs u through c (which must come from Guard.Client), with acct's header when given. It returns the
// status, the content type, the answer's text (an HTML page's visible text, roughly) and whether the page
// looks drawn by script, so its text needs a browser.
func Fetch(ctx context.Context, c *http.Client, u string, acct *Header) (status int, ctype, text string, drawn bool, err error) {
	status, ctype, body, err := get(ctx, c, u, acct)
	if err != nil {
		return 0, "", "", false, err
	}
	text = textOf(ctype, body)
	return status, ctype, text, isHTML(ctype, body) && scriptDrawn(body, text), nil
}

// AsksSignin reports whether a status asked for sign-in or refused access.
func AsksSignin(status int) bool { return signinStatus(status) }
