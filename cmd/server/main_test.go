package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary run as the server, see startServer.
func TestMain(m *testing.M) {
	if os.Getenv("BLAZELOG_TEST_RUN_SERVER") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func serverCommand(t *testing.T, grpc, http string, extra ...string) *exec.Cmd {
	t.Helper()
	return serverCommandWithInit(t, grpc, http, false, extra...)
}

func serverCommandWithInit(t *testing.T, grpc, http string, initDB bool, extra ...string) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yaml")
	config := "server: {grpc_address: '" + grpc + "', http_address: '" + http + "', allow_insecure: true}\n" +
		"metrics: {enabled: false}\ndatabase: {path: '" + filepath.Join(dir, "data", "blazelog.db") + "'}\n"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	if initDB {
		initCmd := exec.CommandContext(ctx, os.Args[0], "init-db", "-c", path)
		initCmd.Env = append(os.Environ(), "BLAZELOG_TEST_RUN_SERVER=1")
		if out, err := initCmd.CombinedOutput(); err != nil {
			t.Fatalf("init-db failed: %v\n%s", err, out)
		}
	}
	cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-c", path}, extra...)...)
	cmd.Env = append(os.Environ(), "BLAZELOG_TEST_RUN_SERVER=1")
	return cmd
}

func TestServerUsesConfiguredAddress(t *testing.T) {
	setGoodSecrets(t)
	configured, override := freeAddress(t), freeAddress(t)
	for name, tt := range map[string]struct {
		args []string
		want string
	}{
		"config file": {nil, configured},
		"flag":        {[]string{"-a", override}, override},
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			cmd := serverCommandWithInit(t, configured, freeAddress(t), true, tt.args...)
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { cmd.Wait(); close(exited) }()
			defer func() { cmd.Process.Kill(); <-exited }()

			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				if conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", tt.want); err == nil {
					conn.Close()
					return
				}
			}
			cmd.Process.Kill()
			<-exited
			t.Fatalf("nothing listens on %s:\n%s", tt.want, output.String())
		})
	}
}

func TestServerRefusesBadSecretBeforeTouchingData(t *testing.T) {
	setGoodSecrets(t)
	t.Setenv("BLAZELOG_JWT_SECRET", "$(openssl rand -base64 32)")
	cmd := serverCommand(t, freeAddress(t), freeAddress(t))
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("server started")
	}
	if !strings.Contains(string(output), "BLAZELOG_JWT_SECRET holds a shell command") {
		t.Errorf("output = %s", output)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cmd.Args[2]), "data")); !os.IsNotExist(err) {
		t.Errorf("data folder was created: %v", err)
	}
}

func TestServerRefusesMissingDBWithoutCreatingFiles(t *testing.T) {
	setGoodSecrets(t)
	cmd := serverCommand(t, freeAddress(t), freeAddress(t))
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("server started without initialized database")
	}
	if !strings.Contains(string(output), "database file not found") {
		t.Errorf("output = %s", output)
	}
	if strings.Contains(string(output), goodKey) {
		t.Errorf("database key leaked in server output")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cmd.Args[2]), "data")); !os.IsNotExist(err) {
		t.Errorf("data folder was created on normal start: %v", err)
	}
}

func TestServerInitDBRefusals(t *testing.T) {
	runInit := func(t *testing.T, cfgPath string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, os.Args[0], "init-db", "-c", cfgPath)
		cmd.Env = append(os.Environ(), "BLAZELOG_TEST_RUN_SERVER=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	writeCfg := func(t *testing.T, dbPath string) string {
		t.Helper()
		cfgPath := filepath.Join(filepath.Dir(dbPath), "server.yaml")
		cfg := "server: {allow_insecure: true}\nmetrics: {enabled: false}\ndatabase: {path: '" + dbPath + "'}\n"
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return cfgPath
	}

	t.Run("refuses missing or weak DB key", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "blazelog.db")
		cfgPath := writeCfg(t, dbPath)

		t.Setenv("BLAZELOG_DB_KEY", "")
		if _, err := runInit(t, cfgPath); err == nil {
			t.Fatal("init-db succeeded without BLAZELOG_DB_KEY")
		}
		t.Setenv("BLAZELOG_DB_KEY", "too-short")
		if _, err := runInit(t, cfgPath); err == nil {
			t.Fatal("init-db succeeded with weak BLAZELOG_DB_KEY")
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("init-db created file on rejected key: %v", err)
		}
	})

	t.Run("refuses existing database unchanged", func(t *testing.T) {
		setGoodSecrets(t)
		dbPath := filepath.Join(t.TempDir(), "blazelog.db")
		cfgPath := writeCfg(t, dbPath)

		if out, err := runInit(t, cfgPath); err != nil {
			t.Fatalf("first init-db failed: %v\n%s", err, out)
		}
		before, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runInit(t, cfgPath); err == nil {
			t.Fatal("second init-db overwrote existing DB")
		}
		after, err := os.ReadFile(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("second init-db modified existing DB bytes")
		}
	})

	t.Run("refuses orphaned WAL sidecar unchanged", func(t *testing.T) {
		setGoodSecrets(t)
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "blazelog.db")
		cfgPath := writeCfg(t, dbPath)
		walPath := dbPath + "-wal"
		if err := os.WriteFile(walPath, []byte("orphan-wal"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := runInit(t, cfgPath); err == nil {
			t.Fatal("init-db succeeded despite orphaned WAL")
		}
		if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
			t.Fatalf("init-db created DB despite orphaned WAL: %v", err)
		}
		got, err := os.ReadFile(walPath)
		if err != nil || string(got) != "orphan-wal" {
			t.Fatalf("orphaned WAL modified: %q err=%v", got, err)
		}
	})

	t.Run("db-path prints configured inline YAML path", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "custom.db")
		cfgPath := writeCfg(t, dbPath)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, os.Args[0], "db-path", "-c", cfgPath)
		cmd.Env = append(os.Environ(), "BLAZELOG_TEST_RUN_SERVER=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("db-path failed: %v\n%s", err, out)
		}
		if strings.TrimSpace(string(out)) != dbPath {
			t.Fatalf("db-path = %q, want %q", strings.TrimSpace(string(out)), dbPath)
		}
	})
}

func TestLocalHealthURL(t *testing.T) {
	for _, tt := range []struct {
		address string
		https   bool
		want    string
	}{
		{":8080", false, "http://127.0.0.1:8080/health/ready"},
		{":8080", true, "https://127.0.0.1:8080/health/ready"},
		{"0.0.0.0:1", true, "https://127.0.0.1:1/health/ready"},
		{"[::]:1", true, "https://127.0.0.1:1/health/ready"},
		{"10.0.0.5:81", false, "http://10.0.0.5:81/health/ready"},
	} {
		cfg := DefaultConfig()
		cfg.Server.HTTPAddress, cfg.Server.HTTPTLS.Enabled = tt.address, tt.https
		if got, err := localHealthURL(cfg); err != nil || got != tt.want {
			t.Errorf("%s: got %q, %v, want %q", tt.address, got, err, tt.want)
		}
	}
	cfg := DefaultConfig()
	cfg.Server.HTTPAddress = "8080"
	if _, err := localHealthURL(cfg); err == nil {
		t.Error("address without a colon accepted")
	}
}

func TestHealthCheckOverHTTPS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()

	if err := healthCmd.Flags().Set("url", server.URL); err != nil {
		t.Fatal(err)
	}
	defer healthCmd.Flags().Set("url", "")
	if err := runHealthCheck(healthCmd, nil); err != nil {
		t.Fatal(err)
	}
}

// The certificate need not name the address the server of the config file listens on.
func TestHealthCheckAsksOwnServer(t *testing.T) {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	var listener net.Listener
	for _, address := range addresses {
		if ip, ok := address.(*net.IPNet); ok && !ip.IP.IsLoopback() && ip.IP.To4() != nil {
			if listener, err = new(net.ListenConfig).Listen(t.Context(), "tcp", net.JoinHostPort(ip.IP.String(), "0")); err == nil {
				break
			}
		}
	}
	if listener == nil {
		t.Skip("this machine has no address besides loopback")
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.Listener.Close()
	server.Listener = listener
	server.StartTLS()
	defer server.Close()

	dir := t.TempDir()
	config := "server: {allow_insecure: true, http_address: '" + listener.Addr().String() + "', http_tls: {enabled: true, cert_file: c, key_file: k}}\n"
	if err := os.MkdirAll(filepath.Join(dir, "configs"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"server.yaml", "server-own.yaml"} {
		if err := os.WriteFile(filepath.Join(dir, "configs", name), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)

	defer func() { configFile, profile = "", "" }()
	for name, flags := range map[string][2]string{
		"--config":  {filepath.Join("configs", "server.yaml"), ""},
		"--profile": {"", "own"},
	} {
		configFile, profile = flags[0], flags[1]
		if err := runHealthCheck(healthCmd, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// An address given by hand is checked against the certificate.
	configFile, profile = "", ""
	if err := healthCmd.Flags().Set("url", "https://"+listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	defer healthCmd.Flags().Set("url", "")
	if err := runHealthCheck(healthCmd, nil); err == nil {
		t.Error("--url: an untrusted certificate was accepted")
	}
}

func TestDBCommandsRejectArgs(t *testing.T) {
	for _, name := range []string{"init-db", "db-path"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.ValidateArgs([]string{"extra"}); err == nil {
			t.Errorf("%s accepted an argument", name)
		}
	}
}
