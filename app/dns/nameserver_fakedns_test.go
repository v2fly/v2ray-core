package dns

import (
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/anypb"

	core "github.com/v2fly/v2ray-core/v5"
	"github.com/v2fly/v2ray-core/v5/app/dns/fakedns"
	"github.com/v2fly/v2ray-core/v5/common"
	"github.com/v2fly/v2ray-core/v5/common/net"
	"github.com/v2fly/v2ray-core/v5/common/serial"
	feature_dns "github.com/v2fly/v2ray-core/v5/features/dns"
)

func TestFakeDNSServerContextResolution(t *testing.T) {
	opt := feature_dns.IPOption{IPv4Enable: true, FakeEnable: true}

	t.Run("instance_without_fakedns_engine", func(t *testing.T) {
		v, err := core.New(&core.Config{
			App: []*anypb.Any{
				serial.ToTypedMessage(&Config{}),
			},
		})
		common.Must(err)
		common.Must(v.Start())
		defer v.Close()

		dnsApp := v.GetFeature(feature_dns.ClientType()).(*DNS)
		server := NewFakeDNSServer(nil)
		if _, err := server.QueryIP(dnsApp.ctx, "example.com", nil, opt, false); err == nil {
			t.Fatal("expected error when Instance has no FakeDNSEngine feature")
		}
	})

	t.Run("instance_with_fakedns_engine_concurrent", func(t *testing.T) {
		v, err := core.New(&core.Config{
			App: []*anypb.Any{
				serial.ToTypedMessage(&fakedns.FakeDnsPool{
					IpPool:  "198.18.0.0/16",
					LruSize: 256,
				}),
				serial.ToTypedMessage(&Config{}),
			},
		})
		common.Must(err)
		common.Must(v.Start())
		defer v.Close()

		dnsApp := v.GetFeature(feature_dns.ClientType()).(*DNS)
		server := NewFakeDNSServer(nil)

		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ips, qerr := server.QueryIP(dnsApp.ctx, "example.com", nil, opt, false)
				if qerr != nil {
					errCh <- qerr
					return
				}
				if len(ips) == 0 {
					errCh <- newError("expected non-empty fake IP")
				}
			}()
		}
		wg.Wait()
		close(errCh)
		for qerr := range errCh {
			t.Fatalf("unexpected concurrent QueryIP error: %v", qerr)
		}
	})
}

func TestFakeDNSEngineNilSafety(t *testing.T) {
	var nilEngine *FakeDNSEngine
	if err := nilEngine.Start(); err != nil {
		t.Fatalf("nil Start returned error: %v", err)
	}
	if err := nilEngine.Close(); err != nil {
		t.Fatalf("nil Close returned error: %v", err)
	}
	if ips := nilEngine.GetFakeIPForDomain("example.com"); len(ips) != 0 {
		t.Fatalf("expected empty IPs from nil engine, got %v", ips)
	}
	if ips := nilEngine.GetFakeIPForDomain3("example.com", true, true); len(ips) != 0 {
		t.Fatalf("expected empty IPs from nil engine, got %v", ips)
	}
	if domain := nilEngine.GetDomainFromFakeDNS(net.ParseAddress("198.18.0.1")); domain != "" {
		t.Fatalf("expected empty domain from nil engine, got %q", domain)
	}
	if nilEngine.IsIPInIPPool(net.ParseAddress("198.18.0.1")) {
		t.Fatal("expected IsIPInIPPool false on nil engine")
	}

	emptyEngine := &FakeDNSEngine{}
	if err := emptyEngine.Start(); err != nil {
		t.Fatalf("empty Start returned error: %v", err)
	}
	if err := emptyEngine.Close(); err != nil {
		t.Fatalf("empty Close returned error: %v", err)
	}
	if ips := emptyEngine.GetFakeIPForDomain3("example.com", true, true); len(ips) != 0 {
		t.Fatalf("expected empty IPs from empty engine, got %v", ips)
	}
	if domain := emptyEngine.GetDomainFromFakeDNS(net.ParseAddress("198.18.0.1")); domain != "" {
		t.Fatalf("expected empty domain from empty engine, got %q", domain)
	}
	if emptyEngine.IsIPInIPPool(net.ParseAddress("198.18.0.1")) {
		t.Fatal("expected IsIPInIPPool false on empty engine")
	}
}
