package utls

import (
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"

	"github.com/v2fly/v2ray-core/v5/transport/internet/security"
	"github.com/v2fly/v2ray-core/v5/transport/internet/tls"
)

// clientHello returns the ALPN and ALPS protocol lists of the ClientHello the
// engine sends, and whether the hello has an ALPS extension at all.
func clientHello(t *testing.T, config *Config, opts ...security.Option) (alpn, alps []string, hasALPS bool) {
	t.Helper()
	engine, err := NewUTLSSecurityEngineFromConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	defer server.Close()
	go func() {
		defer client.Close()
		engine.Client(client, opts...) // nolint: errcheck
	}()

	server.SetReadDeadline(time.Now().Add(10 * time.Second)) // nolint: errcheck
	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		t.Fatal(err)
	}
	record := make([]byte, 5+(int(header[3])<<8|int(header[4])))
	copy(record, header)
	if _, err := io.ReadFull(server, record[5:]); err != nil {
		t.Fatal(err)
	}
	spec, err := (&utls.Fingerprinter{}).FingerprintClientHello(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, extension := range spec.Extensions {
		switch e := extension.(type) {
		case *utls.ALPNExtension:
			alpn = e.AlpnProtocols
		case *utls.ApplicationSettingsExtension:
			alps, hasALPS = e.SupportedProtocols, true
		case *utls.ApplicationSettingsExtensionNew:
			alps, hasALPS = e.SupportedProtocols, true
		}
	}
	return alpn, alps, hasALPS
}

// TestHelloOffersALPSOnlyForItsALPN pins that the ALPS of a ClientHello
// follows its ALPN as the imitated browser does. A hello without ALPN carries
// no ALPS, as BoringSSL sends none without ALPN. From Chromium 122 on, ALPS is
// added only for the protocols in ALPN, so a hello that offers http/1.1 alone,
// as for WebSocket, carries no ALPS for h2; fingerprints of earlier versions
// keep their ALPS for h2 there, as those browsers did.
func TestHelloOffersALPSOnlyForItsALPN(t *testing.T) {
	websocket := security.OptionWithALPN{ALPNs: []string{"http/1.1"}}
	const (
		offersH2 = iota
		http11Only
		noALPN
	)
	paths := []struct {
		name         string
		forceALPN    ForcedALPN
		opts         []security.Option
		nextProtocol []string // the alpn of the TLS settings
		offers       int
	}{
		{"default", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, nil, nil, offersH2},
		{"websocket", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, []security.Option{websocket}, nil, http11Only},
		{"configured-http11", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, nil, []string{"http/1.1"}, http11Only},
		{"configured-h2", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, []security.Option{websocket}, []string{"h2"}, offersH2},
		{"no-alpn", ForcedALPN_NO_ALPN, nil, nil, noALPN},
		{"preset", ForcedALPN_UTLS_PRESET, []security.Option{websocket}, nil, offersH2},
	}
	filtering, keeping := 0, 0
	for name, preset := range clientHelloIDMap {
		if strings.HasPrefix(name, "randomized") {
			continue // every hello draws its own extensions
		}
		hello := func(forceALPN ForcedALPN, nextProtocol []string, opts ...security.Option) (alpn, alps []string, hasALPS bool) {
			return clientHello(t, &Config{
				TlsConfig: &tls.Config{ServerName: "example.com", NextProtocol: nextProtocol},
				Imitate:   name,
				ForceAlpn: forceALPN,
			}, opts...)
		}
		// What the fingerprint itself sends.
		_, presetALPS, presetHasALPS := hello(ForcedALPN_UTLS_PRESET, nil)
		// Of the fingerprints, chrome_auto alone imitates Chromium 122 or
		// later.
		perProtocol := name == "chrome_auto"
		if got := filtersALPSByALPN(preset); got != perProtocol {
			t.Errorf("%s: filters ALPS by ALPN: %v, want %v", name, got, perProtocol)
		}
		if presetHasALPS {
			if perProtocol {
				filtering++
			} else {
				keeping++
			}
		}
		for _, path := range paths {
			alpn, alps, hasALPS := hello(path.forceALPN, path.nextProtocol, path.opts...)
			if perProtocol {
				for _, protocol := range alps {
					if !slices.Contains(alpn, protocol) {
						t.Errorf("%s/%s: ALPS for %q, ALPN %q", path.name, name, protocol, alpn)
					}
				}
			}
			want := presetHasALPS && (path.offers == offersH2 || path.offers == http11Only && !perProtocol)
			if hasALPS != want {
				t.Errorf("%s/%s: ALPS extension present: %v, want %v, ALPN %q", path.name, name, hasALPS, want, alpn)
			} else if want && !slices.Equal(alps, presetALPS) {
				t.Errorf("%s/%s: ALPS %q, fingerprint has %q", path.name, name, alps, presetALPS)
			}
		}
	}
	// Both rules must be exercised.
	if filtering == 0 || keeping == 0 {
		t.Errorf("fingerprints with ALPS: %d filter it by ALPN, %d keep it", filtering, keeping)
	}
}

// TestFiltersALPSByALPN pins the version from which Chromium adds ALPS only
// for the protocols it offers in ALPN.
func TestFiltersALPSByALPN(t *testing.T) {
	for _, test := range []struct {
		preset utls.ClientHelloID
		want   bool
	}{
		{utls.HelloChrome_102, false},
		{utls.HelloChrome_120, false},
		{utls.HelloChrome_120_PQ, false},
		{utls.ClientHelloID{Client: "Chrome", Version: "121"}, false},
		{utls.ClientHelloID{Client: "Chrome", Version: "122"}, true},
		{utls.ClientHelloID{Client: "Chrome", Version: "122_PQ"}, true},
		{utls.HelloChrome_133, true},
		{utls.ClientHelloID{Client: "Chrome", Version: ""}, false},
		{utls.ClientHelloID{Client: "Chrome", Version: "PQ"}, false},
		{utls.HelloEdge_106, false},
		{utls.ClientHelloID{Client: "Edge", Version: "122"}, true},
		{utls.HelloQQ_11_1, false},
		{utls.Hello360_11_0, false},
		{utls.HelloRandomized, false},
	} {
		if got := filtersALPSByALPN(&test.preset); got != test.want {
			t.Errorf("%s %s: %v, want %v", test.preset.Client, test.preset.Version, got, test.want)
		}
	}
}
