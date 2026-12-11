// Package redact removes camera credentials from text that is logged or shown.
package redact

import "regexp"

var (
	// Greedy up to the last "@" before the path: a hand-typed password may
	// itself contain "@".
	userinfo = regexp.MustCompile(`(?i)\b((?:rtsps?|https?)://)[^\s/?#]*@`)
	query    = regexp.MustCompile(`(?i)([?&](?:password|passwd|pwd)=)[^&\s]*`)
)

// URLs masks the credentials of every URL found in s.
func URLs(s string) string {
	return query.ReplaceAllString(userinfo.ReplaceAllString(s, "${1}***@"), "${1}***")
}
