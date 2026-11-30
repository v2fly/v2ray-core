package utls

import (
	"context"
	systls "crypto/tls"
	"slices"
	"strconv"
	"strings"

	utls "github.com/refraction-networking/utls"

	"github.com/v2fly/v2ray-core/v5/common"
	"github.com/v2fly/v2ray-core/v5/common/net"
	"github.com/v2fly/v2ray-core/v5/transport/internet/security"
	"github.com/v2fly/v2ray-core/v5/transport/internet/tls"
)

//go:generate go run github.com/v2fly/v2ray-core/v5/common/errors/errorgen

func NewUTLSSecurityEngineFromConfig(config *Config) (security.Engine, error) {
	if config.TlsConfig == nil {
		return nil, newError("mandatory field tls_config is not specified")
	}
	return &Engine{config: config}, nil
}

type Engine struct {
	config *Config
}

func (e Engine) Client(conn net.Conn, opts ...security.Option) (security.Conn, error) {
	var options []tls.Option
	for _, v := range opts {
		switch s := v.(type) {
		case security.OptionWithALPN:
			if e.config.ForceAlpn == ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY {
				options = append(options, tls.WithNextProto(s.ALPNs...))
			}
		case security.OptionWithDestination:
			options = append(options, tls.WithDestination(s.Dest))
		default:
			return nil, newError("unknown option")
		}
	}
	tlsConfig := e.config.TlsConfig.GetTLSConfig(options...)
	utlsConfig, err := uTLSConfigFromTLSConfig(tlsConfig)
	if err != nil {
		return nil, newError("unable to generate utls config from tls config").Base(err)
	}

	preset, err := nameToUTLSPreset(e.config.Imitate)
	if err != nil {
		return nil, newError("unable to get utls preset from name").Base(err)
	}

	utlsClientConn := utls.UClient(conn, utlsConfig, *preset)

	if e.config.NoSNI {
		err = utlsClientConn.RemoveSNIExtension()
		if err != nil {
			return nil, newError("unable to remove server name indication from utls client hello").Base(err)
		}
	}

	err = utlsClientConn.BuildHandshakeState()
	if err != nil {
		return nil, newError("unable to build utls handshake state").Base(err)
	}

	// ALPN is necessary for protocols like websocket to work. The uTLS setting may be overwritten on call into
	// BuildHandshakeState, so we need to check the original tls settings.
	if tlsConfig.NextProtos != nil {
		for n, v := range utlsClientConn.Extensions {
			if aplnExtension, ok := v.(*utls.ALPNExtension); ok {
				if e.config.ForceAlpn == ForcedALPN_TRANSPORT_PREFERENCE_TAKE_PRIORITY {
					aplnExtension.AlpnProtocols = tlsConfig.NextProtos
					break
				}
				if e.config.ForceAlpn == ForcedALPN_NO_ALPN {
					utlsClientConn.Extensions = append(utlsClientConn.Extensions[:n], utlsClientConn.Extensions[n+1:]...)
					break
				}
			}
		}
		keepALPSWithinALPN(utlsClientConn, filtersALPSByALPN(preset))
	}

	err = utlsClientConn.BuildHandshakeState()
	if err != nil {
		return nil, newError("unable to build utls handshake state after modification").Base(err)
	}

	err = utlsClientConn.Handshake()
	if err != nil {
		return nil, newError("unable to finish utls handshake").Base(err)
	}
	return uTLSClientConnection{utlsClientConn}, nil
}

// chromiumFiltersALPSByALPNSince is the first Chromium major version that adds
// ALPS only for the protocols it offers in ALPN. Earlier versions add ALPS for
// every protocol they have settings for, so their WebSocket hello offers ALPN
// http/1.1 alone next to ALPS for h2.
const chromiumFiltersALPSByALPNSince = 122

// filtersALPSByALPN reports whether the browser that preset imitates adds ALPS
// only for the protocols it offers in ALPN. Edge versions follow Chromium's;
// other clients, QQ Browser and 360 among them, number their versions apart
// from Chromium and imitate releases older than the change.
func filtersALPSByALPN(preset *utls.ClientHelloID) bool {
	if preset.Client != "Chrome" && preset.Client != "Edge" {
		return false
	}
	// The version is the major version, with a suffix in some: "120_PQ".
	digits := strings.IndexFunc(preset.Version, func(r rune) bool { return r < '0' || r > '9' })
	if digits < 0 {
		digits = len(preset.Version)
	}
	major, err := strconv.Atoi(preset.Version[:digits])
	return err == nil && major >= chromiumFiltersALPSByALPNSince
}

// keepALPSWithinALPN makes the ALPS of the hello follow its ALPN as the
// imitated browser does. BoringSSL sends no ALPS extension without ALPN, so a
// hello without ALPN never carries one. With perProtocol, which Chromium does
// from version 122 on, application settings are left only for protocols the
// hello offers, and no ALPS extension when none is left, so a hello that
// offers http/1.1 alone, like the one of a WebSocket dialer, carries no ALPS
// for h2. Without it the fingerprint's ALPS is left as it is.
func keepALPSWithinALPN(uConn *utls.UConn, perProtocol bool) {
	var alpn []string
	for _, extension := range uConn.Extensions {
		if alpnExtension, ok := extension.(*utls.ALPNExtension); ok {
			alpn = alpnExtension.AlpnProtocols
			break
		}
	}
	if len(alpn) > 0 && !perProtocol {
		return
	}
	intersectWithALPNOffered := func(protocols []string) []string {
		return slices.DeleteFunc(slices.Clone(protocols), func(protocol string) bool {
			return !slices.Contains(alpn, protocol)
		})
	}
	extensions := make([]utls.TLSExtension, 0, len(uConn.Extensions))
	for _, extension := range uConn.Extensions {
		switch settings := extension.(type) {
		case *utls.ApplicationSettingsExtension:
			settings.SupportedProtocols = intersectWithALPNOffered(settings.SupportedProtocols)
			if len(settings.SupportedProtocols) == 0 {
				continue
			}
		case *utls.ApplicationSettingsExtensionNew:
			settings.SupportedProtocols = intersectWithALPNOffered(settings.SupportedProtocols)
			if len(settings.SupportedProtocols) == 0 {
				continue
			}
		}
		extensions = append(extensions, extension)
	}
	uConn.Extensions = extensions
}

type uTLSClientConnection struct {
	*utls.UConn
}

func (u uTLSClientConnection) GetConnectionApplicationProtocol() (string, error) {
	if err := u.Handshake(); err != nil {
		return "", err
	}
	return u.ConnectionState().NegotiatedProtocol, nil
}

func uTLSConfigFromTLSConfig(config *systls.Config) (*utls.Config, error) { // nolint: unparam
	uconfig := &utls.Config{
		Rand:                  config.Rand,
		Time:                  config.Time,
		RootCAs:               config.RootCAs,
		NextProtos:            config.NextProtos,
		ServerName:            config.ServerName,
		VerifyPeerCertificate: config.VerifyPeerCertificate,
		InsecureSkipVerify:    config.InsecureSkipVerify,
		ClientAuth:            utls.ClientAuthType(config.ClientAuth),
		ClientCAs:             config.ClientCAs,
	}
	return uconfig, nil
}

func init() {
	common.Must(common.RegisterConfig((*Config)(nil), func(ctx context.Context, config interface{}) (interface{}, error) {
		return NewUTLSSecurityEngineFromConfig(config.(*Config))
	}))
}
