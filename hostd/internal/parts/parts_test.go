package parts

import (
	"strings"
	"testing"
)

func TestPipedConfig(t *testing.T) {
	c := PipedConfig("https://sonare-host-x.tailb61775.ts.net")
	for _, want := range []string{
		"PROXY_PART:https://sonare-host-x.tailb61775.ts.net:8443\n",
		"API_URL:https://sonare-host-x.tailb61775.ts.net\n",
		"BIND_ADDRESS:127.0.0.1\n",
		"PORT:18090\n",
		"DISABLE_TIMERS:true\n",
		"hibernate.connection.url:jdbc:hsqldb:mem:piped;sql.syntax_pgs=true\n",
		"BG_HELPER_URL:http://127.0.0.1:3000\n",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("config is missing %q", want)
		}
	}
	// Before Tailscale is up, media URLs point at the local proxy.
	if c := PipedConfig(""); !strings.Contains(c, "PROXY_PART:http://127.0.0.1:18091\n") {
		t.Errorf("no-Funnel config: %s", c)
	}
}
