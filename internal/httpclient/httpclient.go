// Package httpclient holds what the HTTP clients in this module have in
// common.
package httpclient

import "net/http"

// RefuseRedirects is an http.Client CheckRedirect function that never follows
// a redirect: the client returns the 3xx response itself, with its body
// unread, and the caller treats it like any other unexpected status.
//
// None of the services this module talks to (monerod, monero-wallet-rpc,
// randomx-service) ever redirects. A 3xx can only come from something in
// between, such as a misconfigured proxy, and following it would replay the
// request (307, 308) to whatever host it names, headers and body included,
// or turn it into a bodyless GET (301, 302, 303) whose answer would be read
// as the result of the original call.
func RefuseRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// WithoutRedirects returns a shallow copy of c that refuses redirects, so a
// caller-supplied client can be used for one request without changing it.
// A nil c yields a client with http.Client's zero-value settings.
func WithoutRedirects(c *http.Client) *http.Client {
	var cp http.Client
	if c != nil {
		cp = *c
	}
	cp.CheckRedirect = RefuseRedirects
	return &cp
}
