//go:build !confonly
// +build !confonly

package dns

import (
	"context"
	"sync"

	core "github.com/v2fly/v2ray-core/v5"
	"github.com/v2fly/v2ray-core/v5/common/net"
	"github.com/v2fly/v2ray-core/v5/features/dns"
)

type FakeDNSServer struct {
	mu            sync.RWMutex
	fakeDNSEngine dns.FakeDNSEngine
}

func NewFakeDNSServer(fakeDNSEngine dns.FakeDNSEngine) *FakeDNSServer {
	return &FakeDNSServer{fakeDNSEngine: fakeDNSEngine}
}

func (f *FakeDNSServer) getFakeDNSEngine() dns.FakeDNSEngine {
	if f == nil {
		return nil
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.fakeDNSEngine
}

func (*FakeDNSServer) Name() string {
	return "fakedns"
}

func (f *FakeDNSServer) QueryIP(ctx context.Context, domain string, _ net.IP, opt dns.IPOption, _ bool) ([]net.IP, error) {
	if !opt.FakeEnable {
		return nil, nil // Returning empty ip record with no error will continue DNS lookup, effectively indicating that this server is disabled.
	}
	fakeDNSEngine := f.getFakeDNSEngine()
	if fakeDNSEngine == nil {
		if v := core.FromContext(ctx); v != nil {
			if feat := v.GetFeature(dns.FakeDNSEngineType()); feat != nil {
				if fd, ok := feat.(dns.FakeDNSEngine); ok {
					f.mu.Lock()
					if f.fakeDNSEngine == nil {
						f.fakeDNSEngine = fd
					}
					fakeDNSEngine = f.fakeDNSEngine
					f.mu.Unlock()
				}
			}
		}
		if fakeDNSEngine == nil {
			return nil, newError("Unable to locate a fake DNS Engine").AtError()
		}
	}
	var ips []net.Address
	if fkr0, ok := fakeDNSEngine.(dns.FakeDNSEngineRev0); ok {
		ips = fkr0.GetFakeIPForDomain3(domain, opt.IPv4Enable, opt.IPv6Enable)
	} else {
		ips = filterIP(fakeDNSEngine.GetFakeIPForDomain(domain), opt)
	}

	netIP, err := toNetIP(ips)
	if err != nil {
		return nil, newError("Unable to convert IP to net ip").Base(err).AtError()
	}

	newError(f.Name(), " got answer: ", domain, " -> ", ips).AtInfo().WriteToLog()

	if len(netIP) > 0 {
		return netIP, nil
	}
	return nil, dns.ErrEmptyResponse
}

func isFakeDNS(server Server) bool {
	_, ok := server.(*FakeDNSServer)
	return ok
}
