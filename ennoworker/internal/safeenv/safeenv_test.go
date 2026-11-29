package safeenv

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWhitelistDropsEverythingButLocaleAndPath(t *testing.T) {
	t.Setenv("ENNOTE_BOOTSTRAP_TOKEN", "secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("LANG", "en_US.UTF-8")

	env := Whitelist()
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		assert.Contains(t, []string{"PATH", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TZ"}, name)
	}
	assert.NotContains(t, strings.Join(env, "\n"), "secret")
}
