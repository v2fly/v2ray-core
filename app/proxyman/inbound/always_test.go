package inbound_test

import (
	"bytes"
	"context"
	"io"
	gonet "net"
	"os"
	"path/filepath"
	"testing"
	"time"
	_ "unsafe"

	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/v2fly/v2ray-core/v5"
	"github.com/v2fly/v2ray-core/v5/app/dispatcher"
	"github.com/v2fly/v2ray-core/v5/app/policy"
	"github.com/v2fly/v2ray-core/v5/app/proxyman"
	. "github.com/v2fly/v2ray-core/v5/app/proxyman/inbound"
	_ "github.com/v2fly/v2ray-core/v5/app/proxyman/outbound"
	"github.com/v2fly/v2ray-core/v5/app/router"
	"github.com/v2fly/v2ray-core/v5/app/stats"
	"github.com/v2fly/v2ray-core/v5/common"
	"github.com/v2fly/v2ray-core/v5/common/buf"
	"github.com/v2fly/v2ray-core/v5/common/environment"
	"github.com/v2fly/v2ray-core/v5/common/environment/deferredpersistentstorage"
	"github.com/v2fly/v2ray-core/v5/common/environment/envctx"
	"github.com/v2fly/v2ray-core/v5/common/environment/filesystemimpl"
	"github.com/v2fly/v2ray-core/v5/common/environment/systemnetworkimpl"
	"github.com/v2fly/v2ray-core/v5/common/environment/transientstorageimpl"
	"github.com/v2fly/v2ray-core/v5/common/net"
	"github.com/v2fly/v2ray-core/v5/common/protocol"
	"github.com/v2fly/v2ray-core/v5/common/serial"
	"github.com/v2fly/v2ray-core/v5/proxy/dokodemo"
	"github.com/v2fly/v2ray-core/v5/proxy/freedom"
	"github.com/v2fly/v2ray-core/v5/proxy/http"
	"github.com/v2fly/v2ray-core/v5/proxy/shadowsocks"
	"github.com/v2fly/v2ray-core/v5/proxy/socks"
	_ "github.com/v2fly/v2ray-core/v5/transport/internet/tcp"
)

//go:linkname toContext github.com/v2fly/v2ray-core/v5.toContext
func toContext(ctx context.Context, v *core.Instance) context.Context

func startEchoServer(t *testing.T) (net.Address, net.Port) {
	t.Helper()
	ln, err := gonet.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start echo server: %v", err)
	}
	t.Cleanup(func() {
		_ = ln.Close()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c gonet.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()
	tcpAddr := ln.Addr().(*gonet.TCPAddr)
	return net.IPAddress(tcpAddr.IP), net.Port(tcpAddr.Port)
}

func newTestInstanceAndContext(t *testing.T) (*core.Instance, context.Context) {
	t.Helper()
	config := &core.Config{
		App: []*anypb.Any{
			serial.ToTypedMessage(&stats.Config{}),
			serial.ToTypedMessage(&policy.Config{}),
			serial.ToTypedMessage(&dispatcher.Config{}),
			serial.ToTypedMessage(&proxyman.InboundConfig{}),
			serial.ToTypedMessage(&proxyman.OutboundConfig{}),
			serial.ToTypedMessage(&router.Config{}),
		},
		Outbound: []*core.OutboundHandlerConfig{
			{
				Tag:           "direct",
				ProxySettings: serial.ToTypedMessage(&freedom.Config{}),
			},
		},
	}
	v, err := core.New(config)
	if err != nil {
		t.Fatalf("failed to create core instance: %v", err)
	}
	if err := v.Start(); err != nil {
		t.Fatalf("failed to start core instance: %v", err)
	}
	t.Cleanup(func() {
		_ = v.Close()
	})

	ctx := toContext(context.Background(), v)
	defaultNetworkImpl := systemnetworkimpl.NewSystemNetworkDefault()
	defaultFilesystemImpl := filesystemimpl.NewDefaultFileSystemDefaultImpl()
	deferredPersistentStorageImpl := deferredpersistentstorage.NewDeferredPersistentStorage(ctx)
	rootEnv := environment.NewRootEnvImpl(ctx,
		transientstorageimpl.NewScopedTransientStorageImpl(), defaultNetworkImpl.Dialer(), defaultNetworkImpl.Listener(),
		defaultFilesystemImpl, deferredPersistentStorageImpl)
	proxyEnv := rootEnv.ProxyEnvironment("test-in")
	ctx = envctx.ContextWithEnvironment(ctx, proxyEnv)
	return v, ctx
}

func shortTempSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "v2ds")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	return filepath.Join(dir, "in.sock")
}

func assertUnixEchoRoundTrip(t *testing.T, sockPath string, payload []byte) {
	t.Helper()
	conn, err := gonet.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to dial unix socket %q: %v", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("failed to write payload: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("failed to read echoed payload: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: got %q, want %q", buf, payload)
	}
}

func TestAlwaysOnInboundUnixSocketDokodemo(t *testing.T) {
	echoAddr, echoPort := startEchoServer(t)
	_, ctx := newTestInstanceAndContext(t)
	sockPath := shortTempSocketPath(t)

	receiverCfg := &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.DomainAddress(sockPath)),
	}
	proxyCfg := &dokodemo.Config{
		Address: net.NewIPOrDomain(echoAddr),
		Port:    uint32(echoPort),
		Networks: []net.Network{
			net.Network_TCP,
		},
	}

	h, err := NewAlwaysOnInboundHandler(ctx, "doko-unix", receiverCfg, proxyCfg)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if err := h.Start(); err != nil {
		t.Fatalf("handler.Start failed: %v", err)
	}
	defer func() {
		common.Must(h.Close())
	}()

	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("expected unix socket file %q to exist: %v", sockPath, err)
	}

	assertUnixEchoRoundTrip(t, sockPath, []byte("hello unix dokodemo"))
}

func TestAlwaysOnInboundUnixSocketSocks(t *testing.T) {
	echoAddr, echoPort := startEchoServer(t)
	_, ctx := newTestInstanceAndContext(t)
	sockPath := shortTempSocketPath(t)

	receiverCfg := &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.DomainAddress(sockPath)),
	}
	proxyCfg := &socks.ServerConfig{
		AuthType: socks.AuthType_NO_AUTH,
	}

	h, err := NewAlwaysOnInboundHandler(ctx, "socks-unix", receiverCfg, proxyCfg)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if err := h.Start(); err != nil {
		t.Fatalf("handler.Start failed: %v", err)
	}
	defer func() {
		common.Must(h.Close())
	}()

	conn, err := gonet.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to dial unix socket %q: %v", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	// SOCKS5 greeting: version 5, 1 method, no auth (0x00)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("failed to write socks greeting: %v", err)
	}
	greetingResp := make([]byte, 2)
	if _, err := io.ReadFull(conn, greetingResp); err != nil {
		t.Fatalf("failed to read socks greeting response: %v", err)
	}
	if !bytes.Equal(greetingResp, []byte{0x05, 0x00}) {
		t.Fatalf("unexpected socks greeting response: %v", greetingResp)
	}

	// SOCKS5 CONNECT to 127.0.0.1:echoPort
	ip4 := echoAddr.IP().To4()
	req := []byte{
		0x05, 0x01, 0x00, 0x01,
		ip4[0], ip4[1], ip4[2], ip4[3],
		byte(echoPort >> 8), byte(echoPort),
	}
	if _, err := conn.Write(req); err != nil {
		t.Fatalf("failed to write socks connect: %v", err)
	}
	connectHeader := make([]byte, 4)
	if _, err := io.ReadFull(conn, connectHeader); err != nil {
		t.Fatalf("failed to read socks connect response header: %v", err)
	}
	if connectHeader[1] != 0x00 {
		t.Fatalf("socks connect failed with rep=%d", connectHeader[1])
	}
	switch connectHeader[3] {
	case 0x01:
		if _, err := io.ReadFull(conn, make([]byte, 4+2)); err != nil {
			t.Fatalf("failed to read IPv4 bind address: %v", err)
		}
	case 0x03:
		lenBuf := make([]byte, 1)
		if _, err := io.ReadFull(conn, lenBuf); err != nil {
			t.Fatalf("failed to read domain bind length: %v", err)
		}
		if _, err := io.ReadFull(conn, make([]byte, int(lenBuf[0])+2)); err != nil {
			t.Fatalf("failed to read domain bind address: %v", err)
		}
	case 0x04:
		if _, err := io.ReadFull(conn, make([]byte, 16+2)); err != nil {
			t.Fatalf("failed to read IPv6 bind address: %v", err)
		}
	default:
		t.Fatalf("unexpected socks bind atyp: %d", connectHeader[3])
	}

	payload := []byte("hello unix socks")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("failed to write payload: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("failed to read echoed payload: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: got %q, want %q", buf, payload)
	}
}

func TestAlwaysOnInboundUnixSocketShadowsocks(t *testing.T) {
	echoAddr, echoPort := startEchoServer(t)
	_, ctx := newTestInstanceAndContext(t)
	sockPath := shortTempSocketPath(t)

	ssAccount := &shadowsocks.Account{
		CipherType: shadowsocks.CipherType_AES_128_GCM,
		Password:   "test-password",
	}
	receiverCfg := &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.DomainAddress(sockPath)),
	}
	proxyCfg := &shadowsocks.ServerConfig{
		Network: []net.Network{net.Network_TCP},
		User: &protocol.User{
			Account: serial.ToTypedMessage(ssAccount),
		},
	}

	h, err := NewAlwaysOnInboundHandler(ctx, "ss-unix", receiverCfg, proxyCfg)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if err := h.Start(); err != nil {
		t.Fatalf("handler.Start failed: %v", err)
	}
	defer func() {
		common.Must(h.Close())
	}()

	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("expected unix socket file %q to exist: %v", sockPath, err)
	}

	conn, err := gonet.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to dial unix socket %q: %v", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	memAccount, err := ssAccount.AsAccount()
	if err != nil {
		t.Fatalf("AsAccount failed: %v", err)
	}
	req := &protocol.RequestHeader{
		Version: shadowsocks.Version,
		Command: protocol.RequestCommandTCP,
		Address: echoAddr,
		Port:    echoPort,
		User: &protocol.MemoryUser{
			Account: memAccount,
		},
	}
	ssWriter, err := shadowsocks.WriteTCPRequest(req, conn)
	if err != nil {
		t.Fatalf("WriteTCPRequest failed: %v", err)
	}
	payload := []byte("hello unix shadowsocks")
	mb := buf.MultiBuffer{buf.FromBytes(payload)}
	if err := ssWriter.WriteMultiBuffer(mb); err != nil {
		t.Fatalf("failed to write encrypted payload: %v", err)
	}

	ssReader, err := shadowsocks.ReadTCPResponse(req.User, conn)
	if err != nil {
		t.Fatalf("ReadTCPResponse failed: %v", err)
	}
	respMB, err := ssReader.ReadMultiBuffer()
	if err != nil {
		t.Fatalf("failed to read encrypted response: %v", err)
	}
	defer buf.ReleaseMulti(respMB)

	var got []byte
	for _, b := range respMB {
		got = append(got, b.Bytes()...)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo mismatch: got %q, want %q", got, payload)
	}
}

func TestAlwaysOnInboundUnixSocketHTTPControl(t *testing.T) {
	echoAddr, echoPort := startEchoServer(t)
	_, ctx := newTestInstanceAndContext(t)
	sockPath := shortTempSocketPath(t)

	receiverCfg := &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.DomainAddress(sockPath)),
	}
	proxyCfg := &http.ServerConfig{}

	h, err := NewAlwaysOnInboundHandler(ctx, "http-unix", receiverCfg, proxyCfg)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if err := h.Start(); err != nil {
		t.Fatalf("handler.Start failed: %v", err)
	}
	defer func() {
		common.Must(h.Close())
	}()

	conn, err := gonet.DialTimeout("unix", sockPath, 2*time.Second)
	if err != nil {
		t.Fatalf("failed to dial unix socket %q: %v", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	connectReq := "CONNECT " + net.TCPDestination(echoAddr, echoPort).NetAddr() + " HTTP/1.1\r\nHost: " + net.TCPDestination(echoAddr, echoPort).NetAddr() + "\r\n\r\n"
	if _, err := conn.Write([]byte(connectReq)); err != nil {
		t.Fatalf("failed to write CONNECT request: %v", err)
	}
	respBuf := make([]byte, 64)
	n, err := conn.Read(respBuf)
	if err != nil {
		t.Fatalf("failed to read CONNECT response: %v", err)
	}
	if !bytes.Contains(respBuf[:n], []byte("200 Connection established")) {
		t.Fatalf("unexpected CONNECT response: %q", respBuf[:n])
	}

	payload := []byte("hello unix http")
	if _, err := conn.Write(payload); err != nil {
		t.Fatalf("failed to write payload: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("failed to read echoed payload: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: got %q, want %q", buf, payload)
	}
}

func TestAlwaysOnInboundUnixSocketIgnoresUDPOnlyAndIPWithoutPort(t *testing.T) {
	_, ctx := newTestInstanceAndContext(t)
	sockPath := shortTempSocketPath(t)

	udpOnlyDokodemo := &dokodemo.Config{
		Address:  net.NewIPOrDomain(net.LocalHostIP),
		Port:     1234,
		Networks: []net.Network{net.Network_UDP},
	}
	h1, err := NewAlwaysOnInboundHandler(ctx, "doko-udp", &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.DomainAddress(sockPath)),
	}, udpOnlyDokodemo)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if err := h1.Start(); err != nil {
		t.Fatalf("handler.Start failed: %v", err)
	}
	defer func() {
		common.Must(h1.Close())
	}()
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("expected UDP-only dokodemo not to create unix socket %q, got err=%v", sockPath, err)
	}

	tcpDokodemo := &dokodemo.Config{
		Address:  net.NewIPOrDomain(net.LocalHostIP),
		Port:     1234,
		Networks: []net.Network{net.Network_TCP},
	}
	h2, err := NewAlwaysOnInboundHandler(ctx, "doko-ip-noport", &proxyman.ReceiverConfig{
		Listen: net.NewIPOrDomain(net.LocalHostIP),
	}, tcpDokodemo)
	if err != nil {
		t.Fatalf("NewAlwaysOnInboundHandler failed: %v", err)
	}
	if p, _, _ := h2.GetRandomInboundProxy(); p != nil {
		t.Fatalf("expected no workers for IP address without PortRange")
	}
}
