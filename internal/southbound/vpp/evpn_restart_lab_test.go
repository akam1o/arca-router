//go:build linux && integration

package vpp

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akam1o/arca-router/internal/engine"
	"github.com/akam1o/arca-router/internal/model"
	"github.com/akam1o/arca-router/pkg/device"
	"github.com/akam1o/arca-router/pkg/frr"
	pkgvpp "github.com/akam1o/arca-router/pkg/vpp"
)

// TestEVPNRestartLab uses private sockets, a separate network namespace and
// no PCI plugins. Never stop or connect to the installed VPP instance.
func TestEVPNRestartLab(t *testing.T) {
	if os.Getenv("ARCA_EVPN_RESTART_LAB") != "1" {
		t.Skip("requires root and a disposable VPP process")
	}
	dir, err := os.MkdirTemp("/run", "arca-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// SIGKILL leaves the private API segments in POSIX shared memory.
		for _, suffix := range []string{"-global_vm", "-vpe-api"} {
			path := filepath.Join("/dev/shm", filepath.Base(dir)+suffix)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Error(err)
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	opts := pkgvpp.GovppClientOptions{SocketPath: dir + "/api.sock", StatsSocketPath: dir + "/stats.sock"}
	cli := dir + "/cli.sock"
	conf := fmt.Sprintf(`unix { nodaemon nosyslog runtime-dir %s cli-listen %s pidfile %s/vpp.pid }
api-segment { prefix %s }
socksvr { socket-name %s }
statseg { socket-name %s }
buffers { buffers-per-numa 4096 page-size 4K }
plugins { plugin default { disable } plugin vxlan_plugin.so { enable } plugin tap_plugin.so { enable } plugin linux_cp_plugin.so { enable } }
`, dir, cli, dir, filepath.Base(dir), opts.SocketPath, opts.StatsSocketPath)
	if err := os.WriteFile(dir+"/startup.conf", []byte(conf), 0600); err != nil {
		t.Fatal(err)
	}
	vppctl := func(args ...string) string {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "vppctl", append([]string{"-s", cli}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("vppctl: %v: %s", err, out)
		}
		return string(out)
	}
	show := func() string { return vppctl("show", "l2fib", "bd_id", "10020") }
	startVPP := func(extra int) func() {
		for _, path := range []string{opts.SocketPath, opts.StatsSocketPath, cli} {
			_ = os.Remove(path)
		}
		cmd := exec.Command("unshare", "--net", "vpp", "-c", dir+"/startup.conf")
		cmd.Dir = dir
		log, err := os.CreateTemp(dir, "vpp-log-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			defer log.Close()
			if t.Failed() {
				buf := make([]byte, 4096)
				n, _ := log.ReadAt(buf, 0)
				t.Logf("VPP: %s", buf[:n])
			}
		})
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		stop := func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}
		t.Cleanup(stop)
		deadline := time.Now().Add(6 * time.Second)
		for {
			if _, err := os.Stat(opts.SocketPath); err == nil {
				// Change the interface numbering on every replacement.
				for i := range extra {
					vppctl("create", "loopback", "interface", "instance", fmt.Sprint(i))
				}
				for i := range 2 {
					name := strings.TrimSpace(vppctl("create", "loopback", "interface", "instance", fmt.Sprint(77+i)))
					if name != fmt.Sprintf("loop%d", 77+i) {
						t.Fatalf("create loopback: %s", name)
					}
					vppctl("set", "interface", "tag", name, fmt.Sprintf("pci=0000:00:0%d.0", i+1))
				}
				return stop
			}
			if time.Now().After(deadline) {
				t.Fatal("private VPP did not start")
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	peer := netip.MustParseAddr("192.0.2.2")
	snapshot := frr.EVPNState{
		Peers: map[netip.Addr]bool{peer: true},
		MACs:  map[[6]byte]netip.Addr{{2, 0, 0, 0, 0, 2}: peer},
	}
	read := func(context.Context, int, netip.Addr) (frr.EVPNState, error) { return snapshot, nil }
	const mac = "02:00:00:00:00:02"
	const src, access = "ge-0/0/0", "ge-0/0/1"
	hw := &device.HardwareConfig{Interfaces: []device.PhysicalInterface{
		{Name: src, PCI: "0000:00:01.0", Driver: "af_packet"},
		{Name: access, PCI: "0000:00:02.0", Driver: "af_packet"},
	}}
	cfg := model.NewRouterConfig()
	cfg.Interfaces[src] = &model.InterfaceConfig{Units: map[int]*model.Unit{
		0: {Family: map[string]*model.AddressFamily{"inet": {Addresses: []string{"192.0.2.1/24"}}}},
	}}
	cfg.Interfaces[access] = &model.InterfaceConfig{}
	cfg.Protocols = &model.ProtocolsConfig{EVPN: &model.EVPNConfig{VNIs: map[int]*model.EVPNVNI{
		10020: {VNI: 10020, Type: "l2", BridgeDomain: "lab", SourceInterface: src, AccessInterface: access, SourceAddress: "192.0.2.1"},
	}}}
	ns := filepath.Base(dir)
	if out, err := exec.Command("ip", "netns", "add", ns).CombinedOutput(); err != nil {
		t.Fatalf("create control namespace: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if out, err := exec.Command("ip", "netns", "del", ns).CombinedOutput(); err != nil {
			t.Errorf("delete control namespace: %v: %s", err, out)
		}
	})
	var eng *engine.Engine
	startPlugin := func() *VPPPlugin {
		p := NewVPPPlugin(pkgvpp.NewGovppClientWithOptions(opts), hw, nil)
		p.evpnCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			out, err := exec.CommandContext(ctx, "ip", append([]string{"netns", "exec", ns, name}, args...)...).CombinedOutput()
			if err != nil {
				return nil, fmt.Errorf("%s %v: %w: %s", name, args, err, out)
			}
			return out, nil
		}
		ctx := t.Context()
		if err := p.Init(ctx); err != nil {
			t.Fatal(err)
		}
		eng = engine.NewEngine([]engine.Plugin{p}, p.log)
		if err := eng.Apply(ctx, cfg, "lab", "initial VNI"); err != nil {
			t.Fatal(err)
		}
		p.syncEVPN(ctx, read)
		if fib := show(); strings.Count(fib, mac) != 1 || !strings.Contains(fib, "vxlan_tunnel") {
			t.Fatalf("missing or duplicate MAC: %s", fib)
		}
		return p
	}
	stop := startVPP(0)
	p := startPlugin()
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = startPlugin()
	t.Log("clean plugin restart: MAC restored")
	oldVNI := p.evpnSync[10020]
	if err := p.client.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.ensureProcess(t.Context(), eng); err != nil {
		t.Fatal(err)
	}
	if oldVNI != p.evpnSync[10020] || strings.Count(show(), mac) != 1 {
		t.Fatal("API reconnect replaced live VNI state")
	}
	t.Log("same-process reconnect: retained live MAC and tunnel")
	link := func() string {
		out, err := exec.Command("ip", "-n", ns, "-o", "link", "show", "dev", "arv10020").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.SplitN(string(out), ":", 2)[0]
	}
	linuxIndex := link()
	p.startReconciliation(t.Context(), eng, read)
	t.Cleanup(p.stopReconciliation)
	for cycle := 1; cycle <= 2; cycle++ {
		before, _ := p.GetInterfaceIndex(access)
		stop()
		if cycle == 2 {
			// Outlast a polling interval to exercise an unavailable socket.
			time.Sleep(4 * time.Second)
		}
		stop = startVPP(cycle)
		start := time.Now()
		for {
			fib := show()
			if strings.Count(fib, mac) == 1 && strings.Contains(fib, "vxlan_tunnel") {
				break
			}
			if time.Since(start) > 20*time.Second {
				t.Fatalf("no automatic recovery: %s", fib)
			}
			time.Sleep(200 * time.Millisecond)
		}
		after, ok := p.GetInterfaceIndex(access)
		if !ok || before == after || link() != linuxIndex || !strings.Contains(vppctl("show", "interface", "address", "loop78"), "bd-id 10020") ||
			!strings.Contains(vppctl("show", "interface", "address", "loop77"), "192.0.2.1/24") ||
			strings.Count(vppctl("show", "vxlan", "tunnel"), "vni 10020 ") != 1 {
			t.Fatalf("incorrect replay: access %d -> %d, %s", before, after, vppctl("show", "interface", "address"))
		}
		t.Logf("restart %d: recovered in %s, access index %d -> %d", cycle, time.Since(start), before, after)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	// The same worker must restore plain interfaces without any EVPN configuration.
	plain := NewVPPPlugin(pkgvpp.NewGovppClientWithOptions(opts), hw, nil)
	if err := plain.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	plainCfg := cfg.Clone()
	plainCfg.Protocols = nil
	eng = engine.NewEngine([]engine.Plugin{plain}, plain.log)
	if err := eng.ApplyInitial(t.Context(), plainCfg, 42); err != nil {
		t.Fatal(err)
	}
	before, _ := plain.GetInterfaceIndex(src)
	stop()
	startVPP(3)
	plain.StartReconciliation(t.Context(), eng)
	deadline := time.Now().Add(20 * time.Second)
	for {
		after, ok := plain.GetInterfaceIndex(src)
		if ok && before != after && strings.Contains(vppctl("show", "interface", "address", "loop77"), "192.0.2.1/24") {
			t.Logf("no EVPN: restored address, interface index %d -> %d", before, after)
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no interface recovery without EVPN")
		}
		time.Sleep(200 * time.Millisecond)
	}
}
