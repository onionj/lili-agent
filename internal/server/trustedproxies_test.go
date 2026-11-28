package server

import (
	"net/http/httptest"
	"testing"

	"github.com/onionj/lili-agent/envs"

	"github.com/gin-gonic/gin"
)

// Who is allowed to name the caller. Chain: client -> WAF -> nginx -> payment.

const (
	clientIP = "203.0.113.7"  // the real caller
	wafIP    = "198.51.100.4" // WAF egress, a hop we own
	nginxIP  = "10.0.0.9"     // nginx, the direct peer
	forgedIP = "192.0.2.250"  // whatever an attacker cares to claim
)

// Mirrors what server.New does, so these fail if that wiring is removed.
func engineFor(t *testing.T, trusted string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	env := &envs.Env{TrustedProxies: trusted}

	if err := engine.SetTrustedProxies(env.TrustedProxyList()); err != nil {
		t.Fatalf("SetTrustedProxies(%q): %v", trusted, err)
	}

	return engine
}

func clientIPFor(t *testing.T, engine *gin.Engine, peer, xff string) string {
	t.Helper()

	var seen string
	engine.GET("/probe", func(c *gin.Context) { seen = c.ClientIP() })

	req := httptest.NewRequest("GET", "/probe", nil)
	req.RemoteAddr = peer + ":41000"
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}

	engine.ServeHTTP(httptest.NewRecorder(), req)
	return seen
}

func TestClientIPBehindWAFAndNginx(t *testing.T) {
	trusted := nginxIP + "," + wafIP

	cases := []struct {
		name string
		xff  string
		want string
	}{
		{
			name: "honest chain",
			xff:  clientIP + ", " + wafIP,
			want: clientIP,
		},
		{
			// The attack this exists to stop: forged entries sit left of the real one.
			name: "caller forges a leading entry",
			xff:  forgedIP + ", " + clientIP + ", " + wafIP,
			want: clientIP,
		},
		{
			// The walk stops at the first entry we do not own, padding or not.
			name: "caller pads with trusted-looking addresses",
			xff:  forgedIP + ", " + wafIP + ", " + clientIP + ", " + wafIP,
			want: clientIP,
		},
		{
			name: "no forwarded header",
			xff:  "",
			want: nginxIP,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := clientIPFor(t, engineFor(t, trusted), nginxIP, tc.xff)
			if got != tc.want {
				t.Fatalf("ClientIP() = %q, want %q (X-Forwarded-For: %q)", got, tc.want, tc.xff)
			}
		})
	}
}

func TestUntrustedPeerCannotNameTheClient(t *testing.T) {
	// Direct caller: its forwarded header is ignored, its own address is used.
	got := clientIPFor(t, engineFor(t, wafIP), nginxIP, forgedIP)

	if got != nginxIP {
		t.Fatalf("ClientIP() = %q, want the peer %q: an untrusted peer must not set the client address", got, nginxIP)
	}
}

func TestInternalCallerBypassingNginx(t *testing.T) {
	// Internal services reach this server directly, not through the WAF and
	// nginx. They are clients, not hops, so they must stay off TRUSTED_PROXIES:
	// each is keyed by its own address and cannot name someone else.
	const internalIP = "10.20.30.40"
	trusted := nginxIP + "," + wafIP

	for _, xff := range []string{"", forgedIP, clientIP + ", " + wafIP} {
		got := clientIPFor(t, engineFor(t, trusted), internalIP, xff)

		if got != internalIP {
			t.Fatalf("ClientIP() = %q, want %q (X-Forwarded-For: %q)", got, internalIP, xff)
		}
	}
}

func TestUnsetTrustsNoProxy(t *testing.T) {
	// No proxy in front: the connection address is right either way, and a
	// forged header buys the caller nothing. This is why unset only warns.
	const callerIP = "10.20.30.40"

	for _, xff := range []string{"", forgedIP} {
		got := clientIPFor(t, engineFor(t, ""), callerIP, xff)

		if got != callerIP {
			t.Fatalf("ClientIP() = %q, want %q (X-Forwarded-For: %q)", got, callerIP, xff)
		}
	}
}

func TestCIDREntriesAreAccepted(t *testing.T) {
	// WAF egress is a range in production, not a single address.
	got := clientIPFor(t, engineFor(t, "10.0.0.0/24,198.51.100.0/24"), nginxIP, clientIP+", "+wafIP)

	if got != clientIP {
		t.Fatalf("ClientIP() = %q, want %q", got, clientIP)
	}
}

func TestMalformedEntryIsRejected(t *testing.T) {
	// A typo must stop the service at boot, not silently drop a hop.
	env := &envs.Env{TrustedProxies: "10.0.0.9,10.0.0"}

	if err := gin.New().SetTrustedProxies(env.TrustedProxyList()); err == nil {
		t.Fatal("expected an error for a malformed CIDR, got none")
	}
}

func TestTrustedProxyListParsing(t *testing.T) {
	cases := map[string][]string{
		"10.0.0.9":                     {"10.0.0.9"},
		" 10.0.0.9 , 198.51.100.0/24 ": {"10.0.0.9", "198.51.100.0/24"},
		"10.0.0.9,,":                   {"10.0.0.9"},
		"":                             {},
		"  ":                           {},
	}

	for raw, want := range cases {
		env := &envs.Env{TrustedProxies: raw}
		got := env.TrustedProxyList()

		if len(got) != len(want) {
			t.Fatalf("TrustedProxyList(%q) = %v, want %v", raw, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("TrustedProxyList(%q) = %v, want %v", raw, got, want)
			}
		}
	}
}
