// Package safeenv builds allowlisted child-process environments so worker
// secrets (ENNOTE_BOOTSTRAP_TOKEN and any other ENNOTE_* variable) never
// reach spawned code. Callers add only the variables their child needs.
package safeenv

import (
	"os"
	"strings"
)

var allowed = map[string]bool{"PATH": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true, "TERM": true, "TZ": true}

// Whitelist returns the ambient environment filtered to locale/PATH variables.
func Whitelist() []string {
	var environment []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if allowed[name] {
			environment = append(environment, entry)
		}
	}
	return environment
}
