package workstation

import (
	"strings"
	"testing"
)

func TestRedactSensitiveAuthorizationHeaders(t *testing.T) {
	const credential = "Basic dXNlcjpwYXNzd29yZA=="
	for _, command := range []string{
		"curl -H 'Authorization: " + credential + "' https://example.test",
		"curl -H \"Authorization: " + credential + "\" https://example.test",
		"curl -H 'authorization: " + credential + "' https://example.test",
		"curl -H'Authorization: " + credential + "' https://example.test",
		"curl --header 'Authorization: " + credential + "' https://example.test",
		"curl --header='Authorization: " + credential + "' https://example.test",
	} {
		if got := redactSensitive(command); strings.Contains(got, credential) {
			t.Errorf("redactSensitive(%q) = %q, still contains the credential", command, got)
		}
	}
}
