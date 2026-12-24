package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// shop is the running shop with its trigger.
type shop struct {
	project
	url    string
	client *http.Client
}

// fact is what the trigger noted before it caused an error.
type fact struct {
	ID    string
	Time  int64
	Class string
	File  string
	Line  int
}

// startShop downloads what the version needs, starts the shop and installs it.
func startShop(p *platform, version, name, downloads string, port int, subnet string) (*shop, error) {
	vars, ok := p.Versions[version]
	if !ok {
		return nil, fmt.Errorf("%s has no version %q in platform.yaml", p.name, version)
	}
	folder := filepath.Join(downloads, p.name+"-"+version)
	if err := os.MkdirAll(folder, 0o755); err != nil { // Docker would make it as root on Linux
		return nil, err
	}
	if err := download(vars["DOWNLOAD"], filepath.Join(folder, p.Download)); err != nil {
		return nil, err
	}
	s := &shop{url: fmt.Sprintf("http://127.0.0.1:%d", port), client: &http.Client{Timeout: 3 * time.Minute}}
	s.project = project{name: name, dir: p.dir, env: []string{
		"DOWNLOADS=" + folder, fmt.Sprintf("SHOP_PORT=%d", port), "SHOP_SUBNET=" + subnet + ".3.0/24",
	}}
	for key, value := range vars {
		s.env = append(s.env, key+"="+value)
	}
	if _, err := s.compose("up", "-d", "--wait"); err != nil {
		return s, err
	}
	for try := 0; ; try++ { // any answer will do, the shop is not installed yet
		if _, err := s.get("/"); err == nil {
			break
		} else if try == 60 {
			return s, err
		}
		time.Sleep(2 * time.Second)
	}
	_, err := s.compose("run", "--rm", "-T", "-e", "SHOP_URL="+s.url, "--entrypoint", "/blz/install.sh", "cli")
	return s, err
}

func download(url, to string) error {
	if url == "" {
		return nil
	}
	if _, err := os.Stat(to); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.Create(to + ".part")
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.Body); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(to+".part", to)
}

// get sends a request to the shop and returns the status of the answer.
func (s *shop) get(path string) (int, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.url+path, http.NoBody)
	if err != nil {
		return 0, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, err
}

// facts returns the notes of the trigger by ID.
func (s *shop) facts() (map[string]fact, error) {
	text, err := s.sh("shop", "[ ! -f /state/caused.jsonl ] || cat /state/caused.jsonl")
	if err != nil {
		return nil, err
	}
	out := map[string]fact{}
	dec := json.NewDecoder(strings.NewReader(text))
	for {
		var f fact
		if err := dec.Decode(&f); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("caused.jsonl: %w", err)
		}
		out[f.ID] = f
	}
}

// setClock moves the clock of the shop to a time, from where it goes on; zero is the real time.
func (s *shop) setClock(to time.Time) error {
	shift := 0
	if !to.IsZero() {
		shift = int(time.Until(to).Seconds())
	}
	_, err := s.sh("shop", `echo "$1" > /state/clock.new; chmod 644 /state/clock.new; mv /state/clock.new /state/clock`, fmt.Sprint(shift))
	return err
}

// files lists the existing files of a source.
func (s *shop) files(src *source) ([]string, error) {
	out, err := s.sh("shop", `for f in `+src.Files+`; do [ ! -f "$f" ] || echo "$f"; done`)
	return strings.Fields(out), err
}
