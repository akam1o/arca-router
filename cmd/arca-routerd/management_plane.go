package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/akam1o/arca-router/internal/model"
	nbgrpc "github.com/akam1o/arca-router/internal/northbound/grpc"
	"github.com/akam1o/arca-router/pkg/logger"
	"github.com/akam1o/arca-router/pkg/netconf"
)

// managementReconcileInterval is how often the daemon checks whether a commit
// changed the NETCONF, metrics, web, or SNMP service settings.
const managementReconcileInterval = 2 * time.Second

// daemonManagementPlane owns the gRPC API and the config-driven management
// services. NETCONF, metrics, web, and SNMP follow `system services` and
// `snmp` in the running configuration: a commit that changes them starts,
// stops, or moves the affected service without a daemon restart.
type daemonManagementPlane struct {
	grpcServer   *nbgrpc.Server
	grpcListener net.Listener
	grpcErr      <-chan error
	stopMonitor  context.CancelFunc
	stopRotation context.CancelFunc

	// endpointErr receives failures of running management services.
	endpointErr chan error

	netconfMu     sync.RWMutex
	netconfServer *netconf.SSHServer

	// reconcileMu serializes service changes with Stop.
	reconcileMu    sync.Mutex
	stopped        bool
	deps           *managementPlaneDeps
	netconfListen  string
	metricsListen  string
	webListen      string
	snmpKey        string
	metricsStop    func(context.Context) error
	webStop        func(context.Context) error
	snmpStop       func(context.Context) error
	appliedVersion uint64
}

type managementPlaneDeps struct {
	ctx     context.Context
	flags   *daemonFlags
	runtime *daemonRuntime
	source  metricsSource
	log     *logger.Logger
}

func startDaemonManagementPlane(ctx context.Context, f *daemonFlags, runtime *daemonRuntime, log *logger.Logger) (_ *daemonManagementPlane, err error) {
	plane := &daemonManagementPlane{endpointErr: make(chan error, 4)}
	defer func() {
		if err != nil {
			plane.Stop(log)
		}
	}()

	lis, grpcServerOptions, grpcTransport, err := listenGRPCAPI(f)
	if err != nil {
		return nil, err
	}
	plane.grpcListener = lis
	log.Info("Starting gRPC API",
		slog.String("transport", grpcTransport),
		slog.String("address", lis.Addr().String()),
	)

	grpcServer := nbgrpc.NewServer(runtime.engine, runtime.configStore, slog.Default())
	grpcServer.SetConfigTextParser(parseLegacyRouterConfigText)
	grpcServer.SetVersion(Version)
	grpcServer.SetInterfaceStateCollector(runtime.vppPlugin)
	monitor := &routeMonitor{}
	lcp := newGRPCLCPReconciliationSource(runtime.vppPlugin)
	lcp.netlink = monitor
	grpcServer.SetLCPReconciliationSource(lcp)
	grpcServer.SetBFDOperationalSource(runtime.frrPlugin)
	grpcServer.SetQoSCapabilitySource(runtime.vppPlugin)
	plane.grpcServer = grpcServer

	webAPITokens, err := loadWebAPITokens(f.webAPITokenFile)
	if err != nil {
		return nil, fmt.Errorf("load web API tokens: %w", err)
	}

	observabilitySource := metricsSource{
		identity:         f.serverIdentity,
		netlink:          monitor,
		startedAt:        time.Now(),
		engine:           runtime.engine,
		netconfServer:    plane.currentNETCONFServer,
		datastore:        runtime.datastoreConfig,
		configAPI:        grpcServer,
		telemetryAPI:     grpcServer,
		webAPITokens:     webAPITokens,
		webAPITokenFile:  strings.TrimSpace(f.webAPITokenFile),
		webAPITokenCache: newWebAPITokenCache(f.webAPITokenFile, webAPITokens),
		configSync:       runtime.configSync,
		frr:              runtime.frrPlugin,
		vpp:              runtime.vppPlugin,
	}
	if runtime.configStore != nil {
		observabilitySource.database = runtime.configStore.DatabaseSource()
	}
	grpcServer.SetHAStatusSource(newGRPCHAStatusSource(observabilitySource))

	plane.deps = &managementPlaneDeps{ctx: ctx, flags: f, runtime: runtime, source: observabilitySource, log: log}
	// Services that fail at startup stop the daemon, as before; later commits
	// only log failures so a bad service setting cannot take the router down.
	if err := plane.reconcile(true); err != nil {
		return nil, err
	}

	grpcErr := make(chan error, 1)
	plane.grpcErr = grpcErr
	go func() {
		grpcErr <- grpcServer.ServeWithOptions(lis, grpcServerOptions...)
	}()

	if runtime.vppPlugin != nil {
		monitorCtx, cancel := context.WithCancel(ctx)
		plane.stopMonitor = cancel
		go monitor.run(monitorCtx, runtime.vppPlugin)
		if len(f.routeWatch) > 0 {
			go monitor.watchZebra(monitorCtx)
			go monitor.watchRoutes(monitorCtx, f.routeWatch, runtime.vppPlugin)
		}
	}
	if f.serverIdentity != nil && f.grpcServerCA != "" {
		rotationCtx, cancel := context.WithCancel(ctx)
		plane.stopRotation = cancel
		go f.serverIdentity.watch(rotationCtx)
	}
	go plane.runReconcileLoop(ctx)
	return plane, nil
}

func (p *daemonManagementPlane) currentNETCONFServer() *netconf.SSHServer {
	p.netconfMu.RLock()
	defer p.netconfMu.RUnlock()
	return p.netconfServer
}

func (p *daemonManagementPlane) setNETCONFServer(server *netconf.SSHServer) {
	p.netconfMu.Lock()
	p.netconfServer = server
	p.netconfMu.Unlock()
}

func (p *daemonManagementPlane) runReconcileLoop(ctx context.Context) {
	ticker := time.NewTicker(managementReconcileInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = p.reconcile(false)
		}
	}
}

// reconcile starts, stops, or restarts management services whose effective
// settings differ from what is running. With initial set it returns the first
// failure; otherwise failures are logged and retried after the next commit.
func (p *daemonManagementPlane) reconcile(initial bool) error {
	p.reconcileMu.Lock()
	defer p.reconcileMu.Unlock()
	if p.stopped || p.deps == nil {
		return nil
	}
	d := p.deps
	snapshot := d.runtime.engine.RunningSnapshot()
	version := uint64(0)
	if snapshot != nil {
		version = snapshot.Version
	}
	if !initial && version == p.appliedVersion {
		return nil
	}
	p.appliedVersion = version

	fail := func(service string, err error) error {
		if initial {
			return err
		}
		d.log.Error("Failed to apply management service configuration",
			slog.String("service", service), slog.Any("error", err))
		return nil
	}

	netconfListen := ""
	if d.flags.hostKeyPath != "" {
		netconfListen = effectiveNETCONFListen(d.flags.netconfListen, snapshot)
	}
	if netconfListen != p.netconfListen {
		if server := p.currentNETCONFServer(); server != nil {
			if err := server.Stop(); err != nil {
				d.log.Error("Failed to stop NETCONF server", slog.Any("error", err))
			}
			p.setNETCONFServer(nil)
		}
		p.netconfListen = ""
		if netconfListen != "" {
			server, err := startNETCONFServer(d.ctx, d.flags, d.runtime, d.runtime.engine,
				newNETCONFOperationalStateProvider(d.runtime.vppPlugin, d.runtime.frrPlugin), d.log, netconfListen)
			if err != nil {
				if failErr := fail("netconf", err); failErr != nil {
					return failErr
				}
			} else {
				p.setNETCONFServer(server)
				p.netconfListen = netconfListen
			}
		}
	}

	if server := p.currentNETCONFServer(); server != nil {
		if err := server.SyncConfigUsers(netconfConfigUsers(snapshot)); err != nil {
			d.log.Error("Failed to sync NETCONF users from configuration", slog.Any("error", err))
		}
	}

	metricsListen := effectiveMetricsListen(d.flags.metricsListen, snapshot)
	if metricsListen != p.metricsListen {
		stopDaemonEndpoint(d.log, "metrics endpoint", p.metricsStop)
		p.metricsStop, p.metricsListen = nil, ""
		if metricsListen != "" {
			errCh, stop, err := startMetricsServerWithShutdown(d.ctx, metricsListen, d.source, d.log)
			if err != nil {
				if failErr := fail("metrics", err); failErr != nil {
					return failErr
				}
			} else {
				p.watchEndpoint("metrics endpoint", errCh)
				p.metricsStop, p.metricsListen = stop, metricsListen
			}
		}
	}

	webListen := effectiveWebListen(d.flags.webListen, snapshot)
	if webListen != p.webListen {
		stopDaemonEndpoint(d.log, "web endpoint", p.webStop)
		p.webStop, p.webListen = nil, ""
		if webListen != "" {
			errCh, stop, err := startWebServerWithShutdown(d.ctx, webListen, d.source, d.log)
			if err != nil {
				if failErr := fail("web", err); failErr != nil {
					return failErr
				}
			} else {
				p.watchEndpoint("web endpoint", errCh)
				p.webStop, p.webListen = stop, webListen
			}
		}
	}

	snmpListen := effectiveSNMPListen(d.flags.snmpListen, snapshot)
	snmpCommunity := effectiveSNMPCommunity(d.flags.snmpCommunity, snapshot)
	snmpKey := ""
	if snmpListen != "" {
		snmpKey = snmpListen + "\x00" + snmpCommunity
	}
	if snmpKey != p.snmpKey {
		stopDaemonEndpoint(d.log, "SNMP endpoint", p.snmpStop)
		p.snmpStop, p.snmpKey = nil, ""
		if snmpListen != "" {
			errCh, stop, err := startSNMPServerWithShutdown(d.ctx, snmpListen, snmpCommunity, d.source, d.log)
			if err != nil {
				if failErr := fail("snmp", err); failErr != nil {
					return failErr
				}
			} else {
				p.watchEndpoint("SNMP endpoint", errCh)
				p.snmpStop, p.snmpKey = stop, snmpKey
			}
		}
	}
	return nil
}

// netconfConfigUsers returns the `system login` users of a snapshot in the form
// the NETCONF user database stores them.
func netconfConfigUsers(snapshot *model.ConfigSnapshot) map[string]netconf.ConfigUser {
	users := make(map[string]netconf.ConfigUser)
	if snapshot == nil || snapshot.Config == nil || snapshot.Config.Security == nil {
		return users
	}
	for name, user := range snapshot.Config.Security.Users {
		if user == nil {
			continue
		}
		users[name] = netconf.ConfigUser{PasswordHash: user.Password, Role: user.Role, SSHKey: user.SSHKey}
	}
	return users
}

// watchEndpoint forwards a service failure to Wait. A service stopped by
// reconcile or shutdown reports nil, which is not forwarded.
func (p *daemonManagementPlane) watchEndpoint(name string, errCh <-chan error) {
	if errCh == nil {
		return
	}
	go func() {
		if err := <-errCh; err != nil {
			select {
			case p.endpointErr <- fmt.Errorf("%s stopped: %w", name, err):
			default:
			}
		}
	}()
}

func (p *daemonManagementPlane) Stop(log *logger.Logger) {
	if p == nil {
		return
	}
	p.reconcileMu.Lock()
	p.stopped = true
	if p.stopRotation != nil {
		p.stopRotation()
	}
	if p.stopMonitor != nil {
		p.stopMonitor()
	}
	stopDaemonEndpoint(log, "metrics endpoint", p.metricsStop)
	stopDaemonEndpoint(log, "web endpoint", p.webStop)
	stopDaemonEndpoint(log, "SNMP endpoint", p.snmpStop)
	p.metricsStop, p.webStop, p.snmpStop = nil, nil, nil
	p.reconcileMu.Unlock()
	if p.grpcServer != nil {
		p.grpcServer.Stop()
	}
	if p.grpcListener != nil {
		_ = p.grpcListener.Close()
	}
	if server := p.currentNETCONFServer(); server != nil {
		if err := server.Stop(); err != nil {
			log.Error("Failed to stop NETCONF server", slog.Any("error", err))
		}
	}
}

func stopDaemonEndpoint(log *logger.Logger, name string, stop func(context.Context) error) {
	if stop == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := stop(ctx); err != nil && log != nil {
		log.Error("Failed to stop "+name, slog.Any("error", err))
	}
}

func (p *daemonManagementPlane) Wait(ctx context.Context, log *logger.Logger) error {
	log.Info("Daemon running, waiting for shutdown signal")
	select {
	case <-ctx.Done():
		log.Info("Shutdown signal received, stopping")
		return nil
	case err := <-p.grpcErr:
		return fmt.Errorf("gRPC API stopped: %w", err)
	case err := <-p.endpointErr:
		return err
	}
}
