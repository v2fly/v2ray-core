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

// TestHelloOffersALPSOnlyForItsALPN pins that a ClientHello offers
// application settings only for protocols its ALPN offers. Chromium adds ALPS
// for the protocols it puts in ALPN, so a fingerprint with ALPS for h2 keeps
// it wherever its hello offers h2, and sends no ALPS extension where the
// hello offers http/1.1 alone, as for WebSocket, or no ALPN at all.
func TestHelloOffersALPSOnlyForItsALPN(t *testing.T) {
	websocket := security.OptionWithALPN{ALPNs: []string{"http/1.1"}}
	paths := []struct {
		name         string
		forceALPN    ForcedALPN
		opts         []security.Option
		nextProtocol []string // the alpn of the TLS settings
		keepsALPS    bool
	}{
		{"default", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, nil, nil, true},
		{"websocket", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, []security.Option{websocket}, nil, false},
		{"configured-http11", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, nil, []string{"http/1.1"}, false},
		{"configured-h2", ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY, []security.Option{websocket}, []string{"h2"}, true},
		{"no-alpn", ForcedALPN_NO_ALPN, nil, nil, false},
		{"preset", ForcedALPN_UTLS_PRESET, []security.Option{websocket}, nil, true},
	}
	withALPS := 0
	for name := range clientHelloIDMap {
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
		if presetHasALPS {
			withALPS++
		}
		for _, path := range paths {
			alpn, alps, hasALPS := hello(path.forceALPN, path.nextProtocol, path.opts...)
			for _, protocol := range alps {
				if !slices.Contains(alpn, protocol) {
					t.Errorf("%s/%s: ALPS for %q, ALPN %q", path.name, name, protocol, alpn)
				}
			}
			if want := presetHasALPS && path.keepsALPS; hasALPS != want {
				t.Errorf("%s/%s: ALPS extension present: %v, want %v, ALPN %q", path.name, name, hasALPS, want, alpn)
			} else if want && !slices.Equal(alps, presetALPS) {
				t.Errorf("%s/%s: ALPS %q, fingerprint has %q", path.name, name, alps, presetALPS)
			}
		}
	}
	if withALPS == 0 {
		t.Error("no fingerprint offers ALPS")
	}
}
