package netconf

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"encoding/xml"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akam1o/arca-router/pkg/datastore"
	"github.com/akam1o/arca-router/pkg/logger"
	"golang.org/x/crypto/ssh"
)

func TestCloseSessionReturnsStatusAndPreservesSSHTransport(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Stop() })
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.SyncConfigUsers(map[string]ConfigUser{"lab": {Role: RoleReadOnly, SSHKey: string(ssh.MarshalAuthorizedKey(signer.PublicKey()))}}); err != nil {
		t.Fatal(err)
	}
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(cfg.HostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.ParsePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := ssh.Dial("tcp", testSSHServerListenAddr(t, server), &ssh.ClientConfig{
		User: "lab", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.FixedHostKey(host.PublicKey()), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	timer := time.AfterFunc(10*time.Second, func() { _ = client.Close() })
	defer timer.Stop()
	for range 2 {
		channel, requests, err := client.OpenChannel("session", nil)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := channel.SendRequest("subsystem", true, ssh.Marshal(struct{ Name string }{"netconf"})); err != nil || !ok {
			t.Fatalf("NETCONF request: %t, %v", ok, err)
		}
		const request = `<hello xmlns="urn:ietf:params:xml:ns:netconf:base:1.0"><capabilities><capability>urn:ietf:params:netconf:base:1.0</capability></capabilities></hello>]]>]]>` +
			`<rpc xmlns="urn:ietf:params:xml:ns:netconf:base:1.0" message-id="7"><close-session/></rpc>]]>]]>`
		if _, err := io.WriteString(channel, request); err != nil {
			t.Fatal(err)
		}
		replies, err := io.ReadAll(channel)
		if err != nil {
			t.Fatal(err)
		}
		if status := <-requests; status == nil || status.Type != "exit-status" || string(status.Payload) != "\x00\x00\x00\x00" {
			t.Fatalf("subsystem did not exit cleanly: %v", status)
		}
		if got := string(replies); !strings.Contains(got, `message-id="7"`) || !strings.Contains(got, "<ok") || strings.Count(got, "]]>]]>") != 2 {
			t.Fatalf("incomplete NETCONF close: %s", got)
		}
		if server.sessionMgr.Count() != 0 {
			t.Fatal("closed session still registered")
		}
	}
}

func TestSSHServerStopBeforeStartReleasesProcessLock(t *testing.T) {
	cfg, dbPath := testSSHServerConfig(t, "127.0.0.1:0")
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := server.Stop(); err != nil {
		t.Fatalf("second Stop() error = %v", err)
	}
	assertCanAcquireSQLiteProcessLock(t, dbPath)
}

func TestSSHServerStopAfterStartFailureReleasesProcessLock(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	defer func() { _ = listener.Close() }()

	cfg, dbPath := testSSHServerConfig(t, listener.Addr().String())
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}

	if err := server.Start(context.Background()); err == nil {
		_ = server.Stop()
		t.Fatal("Start() error = nil, want listen failure")
	}
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	assertCanAcquireSQLiteProcessLock(t, dbPath)
}

func TestSSHServerStopClosesIdlePreAuthConnection(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	t.Cleanup(func() { _ = server.Stop() })

	if err := server.Start(context.Background()); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	conn, err := net.Dial("tcp", testSSHServerListenAddr(t, server))
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer func() { _ = conn.Close() }()

	waitForCondition(t, time.Second, func() bool {
		return server.GetMetrics().ActiveConnections > 0
	})

	stopped := make(chan error, 1)
	go func() {
		stopped <- server.Stop()
	}()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("Stop() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop() did not return with idle pre-auth connection")
	}
}

func TestHandleConnectionSetsHandshakeDeadline(t *testing.T) {
	server := newTestConnectionSSHServer(t, 100)
	conn := &deadlineRecordingConn{}

	server.wg.Add(1)
	server.handleConnection(context.Background(), conn)

	if len(conn.deadlines) < 2 {
		t.Fatalf("deadlines recorded = %d, want set and clear", len(conn.deadlines))
	}
	if conn.deadlines[0].IsZero() {
		t.Fatal("first deadline is zero, want handshake deadline")
	}
	if !conn.deadlines[len(conn.deadlines)-1].IsZero() {
		t.Fatalf("last deadline = %s, want zero clear deadline", conn.deadlines[len(conn.deadlines)-1])
	}
	if conn.reads == 0 {
		t.Fatal("connection was not read during SSH handshake")
	}
	if got := atomic.LoadUint64(&server.failedHandshakes); got != 1 {
		t.Fatalf("failed handshakes = %d, want 1", got)
	}
}

func TestHandleConnectionRejectsWhenActiveConnectionsReachLimit(t *testing.T) {
	server := newTestConnectionSSHServer(t, 1)
	atomic.StoreInt32(&server.activeConnections, 1)
	conn := &deadlineRecordingConn{}

	server.wg.Add(1)
	server.handleConnection(context.Background(), conn)

	if conn.reads != 0 {
		t.Fatalf("connection reads = %d, want rejection before SSH handshake", conn.reads)
	}
	if got := atomic.LoadInt32(&server.activeConnections); got != 1 {
		t.Fatalf("active connections = %d, want restored pre-existing count", got)
	}
	if got := atomic.LoadUint64(&server.failedHandshakes); got != 1 {
		t.Fatalf("failed handshakes = %d, want 1", got)
	}
}

func TestSSHServerStartAfterStopRejected(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}

	if err := server.Start(context.Background()); err == nil {
		_ = server.Stop()
		t.Fatal("Start() error = nil after Stop, want rejection")
	}
}

func TestSSHServerSharesDaemonStore(t *testing.T) {
	cfg, path := testSSHServerConfig(t, "127.0.0.1:0")
	ds, lock, err := datastore.NewOwnedDatastore(&datastore.Config{
		Backend: datastore.BackendSQLite, SQLitePath: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	defer func() { _ = ds.Close() }()
	if err := ds.AcquireLock(t.Context(), &datastore.LockRequest{
		Target: datastore.LockTargetCandidate, User: "lab", SessionID: "active",
	}); err != nil {
		t.Fatal(err)
	}
	cfg.SharedDatastore = ds
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Stop(); err != nil {
		t.Fatal(err)
	}
	info, err := ds.GetLockInfo(t.Context(), datastore.LockTargetCandidate)
	if err != nil || !info.IsLocked || info.SessionID != "active" {
		t.Fatalf("parent datastore closed or cleaned: %v", err)
	}
}

func TestSSHServerStopWithStartupCleanupSkipped(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	cfg.SkipDatastoreStartupCleanup = true
	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	if server.processLock != nil {
		t.Fatal("processLock = non-nil, want nil when startup cleanup is skipped")
	}

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
}

func TestSSHServerLifecycleMethodsNilReceiver(t *testing.T) {
	var server *SSHServer

	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if err := server.Start(context.Background()); err == nil {
		t.Fatal("Start() error = nil, want uninitialized server error")
	}
	if metrics := server.GetMetrics(); metrics != (ServerMetrics{}) {
		t.Fatalf("GetMetrics() = %+v, want zero metrics", metrics)
	}
	if err := server.HealthCheck(); err == nil {
		t.Fatal("HealthCheck() error = nil, want unavailable server error")
	}
}

func TestSSHServerLifecycleMethodsZeroValue(t *testing.T) {
	server := &SSHServer{}

	if err := server.Start(context.Background()); err == nil {
		t.Fatal("Start() error = nil, want uninitialized server error")
	}
	if err := server.Stop(); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if metrics := server.GetMetrics(); metrics != (ServerMetrics{}) {
		t.Fatalf("GetMetrics() = %+v, want zero metrics", metrics)
	}
	if err := server.HealthCheck(); err == nil {
		t.Fatal("HealthCheck() error = nil, want not accepting error")
	}
}

func TestNewSSHServerDefaultsPartialConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := &SSHConfig{
		ListenAddr:    "127.0.0.1:0",
		HostKeyPath:   filepath.Join(dir, "ssh_host_ed25519_key"),
		UserDBPath:    filepath.Join(dir, "users.db"),
		DatastorePath: filepath.Join(dir, "config.db"),
	}

	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Errorf("Stop() error = %v", err)
		}
	})

	defaults := DefaultSSHConfig()
	if server.config == cfg {
		t.Fatal("NewSSHServer reused caller config, want defensive copy")
	}
	if server.config.ListenAddr != cfg.ListenAddr {
		t.Fatalf("ListenAddr = %q, want %q", server.config.ListenAddr, cfg.ListenAddr)
	}
	if server.config.HostKeyPath != cfg.HostKeyPath {
		t.Fatalf("HostKeyPath = %q, want %q", server.config.HostKeyPath, cfg.HostKeyPath)
	}
	if server.config.UserDBPath != cfg.UserDBPath {
		t.Fatalf("UserDBPath = %q, want %q", server.config.UserDBPath, cfg.UserDBPath)
	}
	if server.config.DatastorePath != cfg.DatastorePath {
		t.Fatalf("DatastorePath = %q, want %q", server.config.DatastorePath, cfg.DatastorePath)
	}
	if server.config.IdleTimeout != defaults.IdleTimeout {
		t.Fatalf("IdleTimeout = %s, want %s", server.config.IdleTimeout, defaults.IdleTimeout)
	}
	if server.config.AbsoluteTimeout != defaults.AbsoluteTimeout {
		t.Fatalf("AbsoluteTimeout = %s, want %s", server.config.AbsoluteTimeout, defaults.AbsoluteTimeout)
	}
	if server.config.MaxSessions != defaults.MaxSessions {
		t.Fatalf("MaxSessions = %d, want %d", server.config.MaxSessions, defaults.MaxSessions)
	}
	if server.config.IPFailureLimit != defaults.IPFailureLimit {
		t.Fatalf("IPFailureLimit = %d, want %d", server.config.IPFailureLimit, defaults.IPFailureLimit)
	}
	if server.config.UserFailureLimit != defaults.UserFailureLimit {
		t.Fatalf("UserFailureLimit = %d, want %d", server.config.UserFailureLimit, defaults.UserFailureLimit)
	}
	if server.config.IPLockoutWindow != defaults.IPLockoutWindow {
		t.Fatalf("IPLockoutWindow = %s, want %s", server.config.IPLockoutWindow, defaults.IPLockoutWindow)
	}
	if server.config.UserLockoutWindow != defaults.UserLockoutWindow {
		t.Fatalf("UserLockoutWindow = %s, want %s", server.config.UserLockoutWindow, defaults.UserLockoutWindow)
	}
	if server.config.LockoutDuration != defaults.LockoutDuration {
		t.Fatalf("LockoutDuration = %s, want %s", server.config.LockoutDuration, defaults.LockoutDuration)
	}
	if !server.config.AdvertiseStandardXPath {
		t.Fatal("AdvertiseStandardXPath = false, want default standard :xpath advertisement")
	}
	if !slices.Equal(server.config.SSHCiphers, defaults.SSHCiphers) {
		t.Fatalf("SSHCiphers = %v, want %v", server.config.SSHCiphers, defaults.SSHCiphers)
	}
	if !slices.Equal(server.config.SSHKeyExchanges, defaults.SSHKeyExchanges) {
		t.Fatalf("SSHKeyExchanges = %v, want %v", server.config.SSHKeyExchanges, defaults.SSHKeyExchanges)
	}
	if !slices.Equal(server.config.SSHMACs, defaults.SSHMACs) {
		t.Fatalf("SSHMACs = %v, want %v", server.config.SSHMACs, defaults.SSHMACs)
	}
	if !slices.Equal(server.sshConfig.Ciphers, defaults.SSHCiphers) {
		t.Fatalf("ssh ciphers = %v, want %v", server.sshConfig.Ciphers, defaults.SSHCiphers)
	}
	if !slices.Equal(server.sshConfig.KeyExchanges, defaults.SSHKeyExchanges) {
		t.Fatalf("ssh key exchanges = %v, want %v", server.sshConfig.KeyExchanges, defaults.SSHKeyExchanges)
	}
	if !slices.Equal(server.sshConfig.MACs, defaults.SSHMACs) {
		t.Fatalf("ssh MACs = %v, want %v", server.sshConfig.MACs, defaults.SSHMACs)
	}
	if cfg.IdleTimeout != 0 ||
		cfg.AbsoluteTimeout != 0 ||
		cfg.MaxSessions != 0 ||
		cfg.IPFailureLimit != 0 ||
		cfg.UserFailureLimit != 0 ||
		cfg.IPLockoutWindow != 0 ||
		cfg.UserLockoutWindow != 0 ||
		cfg.LockoutDuration != 0 ||
		len(cfg.SSHCiphers) != 0 ||
		len(cfg.SSHKeyExchanges) != 0 ||
		len(cfg.SSHMACs) != 0 {
		t.Fatalf("caller config was mutated: %+v", cfg)
	}
}

func TestNewSSHServerRestrictsExistingHostKeyPermissions(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	writeTestHostKey(t, cfg.HostKeyPath, 0o644)

	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	t.Cleanup(func() { _ = server.Stop() })

	info, err := os.Stat(cfg.HostKeyPath)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", cfg.HostKeyPath, err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("host key mode = %04o, want 0600", got)
	}
}

func TestNewSSHServerRejectsSymlinkHostKeyWithoutChmodTarget(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	targetPath := filepath.Join(filepath.Dir(cfg.HostKeyPath), "target-key")

	if err := os.WriteFile(targetPath, []byte("not-a-host-key"), 0o644); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", targetPath, err)
	}
	if err := os.Chmod(targetPath, 0o644); err != nil {
		t.Fatalf("Chmod(%s) error = %v", targetPath, err)
	}
	if err := os.Symlink(targetPath, cfg.HostKeyPath); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	server, err := NewSSHServer(cfg)
	if err == nil {
		_ = server.Stop()
		t.Fatal("NewSSHServer() error = nil, want symlink host key rejection")
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("NewSSHServer() error = %v, want symbolic link rejection", err)
	}

	info, statErr := os.Stat(targetPath)
	if statErr != nil {
		t.Fatalf("Stat(%s) error = %v", targetPath, statErr)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("target key mode = %04o, want unchanged 0644", got)
	}
}

func TestNewSSHServerRejectsSymlinkHostKeyDirectory(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "target")
	linkDir := filepath.Join(dir, "keys")
	cfg.HostKeyPath = filepath.Join(linkDir, "ssh_host_ed25519_key")

	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatalf("Mkdir(%s) error = %v", targetDir, err)
	}
	if err := os.Symlink(targetDir, linkDir); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	server, err := NewSSHServer(cfg)
	if err == nil {
		_ = server.Stop()
		t.Fatal("NewSSHServer() error = nil, want symlink host key directory rejection")
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("NewSSHServer() error = %v, want symbolic link rejection", err)
	}
	if _, statErr := os.Stat(filepath.Join(targetDir, "ssh_host_ed25519_key")); !os.IsNotExist(statErr) {
		t.Fatalf("generated host key stat error = %v, want not exist", statErr)
	}
}

func TestNewSSHServerRestrictsExistingHostKeyDirectoryPermissions(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	hostKeyDir := filepath.Dir(cfg.HostKeyPath)
	if err := os.Chmod(hostKeyDir, 0o777); err != nil {
		t.Fatalf("Chmod(%s) error = %v", hostKeyDir, err)
	}

	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	t.Cleanup(func() { _ = server.Stop() })

	info, err := os.Stat(hostKeyDir)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", hostKeyDir, err)
	}
	if got := info.Mode().Perm(); got != 0o750 {
		t.Fatalf("host key directory mode = %04o, want 0750", got)
	}
}

func TestWriteHostKeyFileRejectsExistingSymlink(t *testing.T) {
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "target-key")
	linkPath := filepath.Join(dir, "ssh_host_ed25519_key")
	original := []byte("existing-key-data")

	if err := os.WriteFile(targetPath, original, 0o600); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", targetPath, err)
	}
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	err := writeHostKeyFile(linkPath, []byte("replacement-key-data"))
	if err == nil {
		t.Fatal("writeHostKeyFile() error = nil, want existing symlink rejection")
	}

	got, readErr := os.ReadFile(targetPath)
	if readErr != nil {
		t.Fatalf("ReadFile(%s) error = %v", targetPath, readErr)
	}
	if string(got) != string(original) {
		t.Fatalf("target key content = %q, want unchanged %q", got, original)
	}
	if _, statErr := os.Lstat(linkPath); statErr != nil {
		t.Fatalf("Lstat(%s) error = %v, want symlink preserved", linkPath, statErr)
	}
}

func TestLoadOrGenerateHostKeyRejectsHardLinkedExistingKey(t *testing.T) {
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "target-key")
	linkPath := filepath.Join(dir, "hard-linked-key")
	writeTestHostKey(t, targetPath, 0o600)
	if err := os.Link(targetPath, linkPath); err != nil {
		t.Skipf("hard links not supported: %v", err)
	}

	_, err := loadOrGenerateHostKey(linkPath, logger.New("test", logger.DefaultConfig()))
	if err == nil {
		t.Fatal("loadOrGenerateHostKey() error = nil, want hard link rejection")
	}
	if !strings.Contains(err.Error(), "multiple hard links") {
		t.Fatalf("loadOrGenerateHostKey() error = %v, want hard link rejection", err)
	}
}

func TestNewSSHServerCanDisableStandardXPath(t *testing.T) {
	cfg, _ := testSSHServerConfig(t, "127.0.0.1:0")
	cfg.DisableStandardXPath = true

	server, err := NewSSHServer(cfg)
	if err != nil {
		t.Fatalf("NewSSHServer() error = %v", err)
	}
	t.Cleanup(func() {
		if err := server.Stop(); err != nil {
			t.Errorf("Stop() error = %v", err)
		}
	})

	if server.config.AdvertiseStandardXPath {
		t.Fatal("AdvertiseStandardXPath = true, want explicit standard :xpath suppression")
	}
}

func TestDefaultSSHConfigCiphersIncludeClientInteropWithoutCBC(t *testing.T) {
	ciphers := DefaultSSHConfig().SSHCiphers
	for _, cipher := range []string{"aes256-ctr", "aes128-ctr"} {
		if !slices.Contains(ciphers, cipher) {
			t.Fatalf("default SSH ciphers = %v, want %s for NETCONF client interop", ciphers, cipher)
		}
	}
	for _, cipher := range []string{"aes128-cbc", "aes192-cbc", "aes256-cbc", "3des-cbc"} {
		if slices.Contains(ciphers, cipher) {
			t.Fatalf("default SSH ciphers = %v, want legacy CBC/3DES cipher %s omitted", ciphers, cipher)
		}
	}
}

func TestMarshalErrorReplyFallsBackWithoutInvalidReplyAttrs(t *testing.T) {
	data, err := marshalErrorReply("101", ErrOperationFailed("reply serialization failed"), []xml.Attr{
		{Name: xml.Name{Local: ""}, Value: "bad"},
	})
	if err != nil {
		t.Fatalf("marshalErrorReply() error = %v", err)
	}

	xmlData := string(data)
	if !strings.Contains(xmlData, `<rpc-reply xmlns="urn:ietf:params:xml:ns:netconf:base:1.0" message-id="101"`) {
		t.Fatalf("marshalErrorReply() = %s, want rpc-reply message-id", xmlData)
	}
	if strings.Contains(xmlData, "bad") {
		t.Fatalf("marshalErrorReply() = %s, want invalid reply attributes omitted", xmlData)
	}
	if !strings.Contains(xmlData, "reply serialization failed") {
		t.Fatalf("marshalErrorReply() = %s, want original RPC error", xmlData)
	}
}

func TestSSHServerHookSettersNilReceiver(t *testing.T) {
	var server *SSHServer

	server.SetCommitHook(nil)
	server.SetOperationalStateProvider(nil)
}

func newTestConnectionSSHServer(t *testing.T, maxSessions int) *SSHServer {
	t.Helper()

	cfg := DefaultSSHConfig()
	cfg.MaxSessions = maxSessions
	log := logger.New("test", logger.DefaultConfig())
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatalf("NewSignerFromKey() error = %v", err)
	}
	sshConfig := &ssh.ServerConfig{NoClientAuth: true}
	sshConfig.AddHostKey(signer)
	return &SSHServer{
		config:      cfg,
		sessionMgr:  NewSessionManager(cfg, nil, log),
		sshConfig:   sshConfig,
		activeConns: make(map[net.Conn]struct{}),
		log:         log,
	}
}

type deadlineRecordingConn struct {
	reads     int
	closed    bool
	deadlines []time.Time
}

func (c *deadlineRecordingConn) Read([]byte) (int, error) {
	c.reads++
	return 0, io.EOF
}

func (c *deadlineRecordingConn) Write(b []byte) (int, error) {
	return len(b), nil
}

func (c *deadlineRecordingConn) Close() error {
	c.closed = true
	return nil
}

func (c *deadlineRecordingConn) LocalAddr() net.Addr {
	return testConnAddr("local")
}

func (c *deadlineRecordingConn) RemoteAddr() net.Addr {
	return testConnAddr("remote")
}

func (c *deadlineRecordingConn) SetDeadline(t time.Time) error {
	c.deadlines = append(c.deadlines, t)
	return nil
}

func (c *deadlineRecordingConn) SetReadDeadline(time.Time) error {
	return nil
}

func (c *deadlineRecordingConn) SetWriteDeadline(time.Time) error {
	return nil
}

type testConnAddr string

func (a testConnAddr) Network() string { return "tcp" }
func (a testConnAddr) String() string  { return string(a) }

func testSSHServerConfig(t *testing.T, listenAddr string) (*SSHConfig, string) {
	t.Helper()

	dir := t.TempDir()
	cfg := DefaultSSHConfig()
	cfg.ListenAddr = listenAddr
	cfg.HostKeyPath = filepath.Join(dir, "ssh_host_ed25519_key")
	cfg.UserDBPath = filepath.Join(dir, "users.db")
	cfg.DatastorePath = filepath.Join(dir, "config.db")

	return cfg, cfg.DatastorePath
}

func writeTestHostKey(t *testing.T, path string, mode os.FileMode) {
	t.Helper()

	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	pemBlock, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		t.Fatalf("MarshalPrivateKey() error = %v", err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(pemBlock), mode); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("Chmod(%s) error = %v", path, err)
	}
}

func testSSHServerListenAddr(t *testing.T, server *SSHServer) string {
	t.Helper()

	server.mu.Lock()
	defer server.mu.Unlock()
	if server.listener == nil {
		t.Fatal("server listener is nil")
	}
	return server.listener.Addr().String()
}

func waitForCondition(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

func assertCanAcquireSQLiteProcessLock(t *testing.T, dbPath string) {
	t.Helper()

	lock, err := datastore.AcquireSQLiteProcessLock(dbPath)
	if err != nil {
		t.Fatalf("AcquireSQLiteProcessLock() error = %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatalf("ProcessLock Close() error = %v", err)
	}
}
