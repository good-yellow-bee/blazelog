package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/good-yellow-bee/blazelog/test/bench/ledger"
)

// blazelog is an install of this checkout made with the steps of docs/guides/first-run.md.
type blazelog struct {
	project
	url    string
	client *http.Client
	token  string
}

// installBlazelog prepares the documented install in its own folder. Only what must differ from it
// is set in a second compose file: names, networks, memory limits and the logs of the shop.
func installBlazelog(repo, dir, name string, port int, subnet string, shop *project, p *platform) (*blazelog, error) {
	docker := filepath.Join(repo, "deployments", "docker")
	for _, file := range []string{"docker-compose.yml", "setup.sh", "config/server.yaml", "config/agent.yaml"} {
		data, err := os.ReadFile(filepath.Join(docker, file))
		if err != nil {
			return nil, err
		}
		to := filepath.Join(dir, file)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(to, data, 0o600); err != nil { // #nosec G703 -- fixed names in a folder of this run
			return nil, err
		}
	}
	if err := agentConfig(filepath.Join(dir, "config", "agent.yaml"), p); err != nil {
		return nil, err
	}

	type m = map[string]any
	mounts, volumes := []string{}, m{}
	for volume, place := range p.Volumes {
		mounts = append(mounts, "shop-"+volume+":"+place+":ro")
		volumes["shop-"+volume] = m{"external": true, "name": shop.name + "_" + volume}
	}
	network := func(n int) m {
		return m{"ipam": m{"config": []m{{"subnet": fmt.Sprintf("%s.%d.0/24", subnet, n)}}}}
	}
	override, err := yaml.Marshal(m{
		"services": m{
			"server":     m{"image": *prefix + "/server", "build": m{"context": repo}},
			"agent":      m{"image": *prefix + "/agent", "build": m{"context": repo}, "mem_limit": "256m", "volumes": mounts},
			"clickhouse": m{"mem_limit": "3g"},
		},
		"volumes":  volumes,
		"networks": m{"blazelog": network(1), "database": network(2)},
	})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "shop.yml"), override, 0o600); err != nil {
		return nil, err
	}

	b := &blazelog{url: fmt.Sprintf("https://localhost:%d", port), project: project{name: name, dir: dir, env: []string{
		"COMPOSE_FILE=docker-compose.yml:shop.yml",
		fmt.Sprintf("BLAZELOG_HTTP_PORT=127.0.0.1:%d", port),
		fmt.Sprintf("BLAZELOG_GRPC_PORT=127.0.0.1:%d", port+1),
		fmt.Sprintf("BLAZELOG_METRICS_PORT=%d", port+2),
	}}}
	if _, err := command(dir, b.environ(), "bash", "setup.sh"); err != nil {
		return b, err
	}
	if _, err := b.compose("up", "-d", "--build", "--wait"); err != nil {
		return b, err
	}
	if _, err := command(dir, b.environ(), "bash", "setup.sh", "--agent-key", "agent", "my-shop"); err != nil {
		return b, err
	}
	ca, err := os.ReadFile(filepath.Join(dir, "certs", "ca", "ca.crt"))
	if err != nil {
		return b, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return b, fmt.Errorf("no certificate in certs/ca/ca.crt")
	}
	b.client = &http.Client{Timeout: time.Minute, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	if err := b.login(); err != nil {
		return b, err
	}
	return b, nil
}

// agentConfig replaces the sources of the documented configuration with those of the shop.
func agentConfig(path string, p *platform) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil {
		return err
	}
	var sources []map[string]any
	for _, name := range slices.Sorted(maps.Keys(p.Sources)) {
		s := p.Sources[name]
		entry := map[string]any{"name": name, "type": s.Type, "path": s.Path}
		if s.Timezone != "" {
			entry["timezone"] = s.Timezone
		}
		sources = append(sources, entry)
	}
	config["sources"] = sources
	if data, err = yaml.Marshal(config); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func (b *blazelog) startAgent() error {
	_, err := b.compose("--profile", "agent", "up", "-d", "--build", "--wait", "agent")
	return err
}

func (b *blazelog) login() error {
	env, err := os.ReadFile(filepath.Join(b.dir, ".env"))
	if err != nil {
		return err
	}
	password := ""
	for line := range strings.Lines(string(env)) {
		if value, ok := strings.CutPrefix(line, "BLAZELOG_BOOTSTRAP_ADMIN_PASSWORD="); ok {
			password = strings.TrimSpace(value)
		}
	}
	body, err := json.Marshal(map[string]string{"username": "admin", "password": password})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, b.url+"/api/v1/auth/login", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return err
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	if err := decode(resp, &answer); err != nil {
		return err
	}
	b.token = answer.AccessToken
	return nil
}

func decode(resp *http.Response, data any) error {
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s: %.300s", resp.Request.URL.Path, resp.Status, body)
	}
	return json.Unmarshal(body, &struct {
		Data any `json:"data"`
	}{data})
}

// window is a span of time to ask the API for.
type window struct{ from, to time.Time }

type shownRow struct {
	Source string
	ledger.Row
}

// rows returns every entry of the windows from GET /api/v1/logs, all pages.
func (b *blazelog) rows(windows []window) ([]shownRow, error) {
	var out []shownRow
	for _, w := range windows {
		for page, pages := 1, 1; page <= pages; page++ {
			var answer struct {
				Items []struct {
					Timestamp time.Time
					Level     string
					Message   string
					Source    string
					Type      string
					Fields    map[string]any
				}
				TotalPages int `json:"total_pages"`
			}
			query := url.Values{
				"start": {w.from.UTC().Format(time.RFC3339)}, "end": {w.to.UTC().Format(time.RFC3339)},
				"page": {strconv.Itoa(page)}, "per_page": {"1000"}, "order": {"timestamp"}, "order_dir": {"asc"},
			}
			if err := b.get("/api/v1/logs?"+query.Encode(), &answer); err != nil {
				return nil, err
			}
			pages = answer.TotalPages
			for _, item := range answer.Items {
				row := ledger.Row{Message: item.Message, Time: item.Timestamp, Level: item.Level, Type: item.Type, Fields: item.Fields}
				row.Trace, _ = item.Fields["stack_trace"].(string)
				row.Extra = texts(item.Fields, nil)
				out = append(out, shownRow{item.Source, row})
			}
		}
	}
	return out, nil
}

// get asks the API. It signs in again when the token is over, and waits when it asked too often.
func (b *blazelog) get(path string, data any) error {
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, b.url+path, http.NoBody)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+b.token)
		resp, err := b.client.Do(req)
		if err != nil {
			return err
		}
		if try == 5 || resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusTooManyRequests {
			return decode(resp, data)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			time.Sleep(20 * time.Second)
		} else if err := b.login(); err != nil {
			return err
		}
	}
}

func texts(value any, out []string) []string {
	switch value := value.(type) {
	case string:
		return append(out, value)
	case []any:
		for _, item := range value {
			out = texts(item, out)
		}
	case map[string]any:
		for _, item := range value {
			out = texts(item, out)
		}
	}
	return out
}
