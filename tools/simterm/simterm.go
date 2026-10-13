package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// A device is one iPhone Simulator the pane can show.
type Device struct {
	UDID    string
	Name    string
	Runtime string
	State   string
	Booted  bool
}

type stream struct {
	URL string `json:"url"`
}

type opt struct {
	App     string
	Bundle  string
	Name    string
	Build   bool
	Project string
	Derived string
}

type runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ParseDevices reads simctl list -j. It skips unavailable rows.
func ParseDevices(raw []byte) ([]Device, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, errors.New("device JSON is not valid")
	}
	var body struct {
		Devices map[string][]*struct {
			UDID        string `json:"udid"`
			Name        string `json:"name"`
			State       string `json:"state"`
			IsAvailable bool   `json:"isAvailable"`
		} `json:"devices"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, errors.New("device JSON is not valid")
	}
	var out []Device
	for key, rows := range body.Devices {
		runtime := runtimeOf(key)
		for _, row := range rows {
			if row == nil || !row.IsAvailable || row.UDID == "" || row.Name == "" {
				continue
			}
			out = append(out, Device{
				UDID:    row.UDID,
				Name:    row.Name,
				Runtime: runtime,
				State:   row.State,
				Booted:  row.State == "Booted",
			})
		}
	}
	return out, nil
}

// Pick chooses the phone the pane shows.
// A booted iPhone wins. Otherwise the newest iPhone Pro wins.
// name selects that phone on the newest runtime.
func Pick(devices []Device, name string) (Device, error) {
	var best Device
	found := false
	for _, device := range devices {
		if !candidate(device, name) {
			continue
		}
		if !found || better(device, best, name) {
			best = device
			found = true
		}
	}
	if !found {
		return Device{}, errors.New("no iPhone is available")
	}
	return best, nil
}

// ParseStreams reads serve-sim --list or --detach JSON.
func ParseStreams(raw []byte) ([]stream, error) {
	raw = jsonPayload(raw)
	if len(raw) == 0 {
		return nil, nil
	}
	if raw[0] == '[' {
		var list []stream
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, errors.New("preview JSON is not valid")
		}
		return list, nil
	}
	var one stream
	if err := json.Unmarshal(raw, &one); err != nil {
		return nil, errors.New("preview JSON is not valid")
	}
	if one.URL == "" {
		return nil, nil
	}
	return []stream{one}, nil
}

// PreviewURL returns the first non-empty preview URL.
func PreviewURL(streams []stream) string {
	for _, item := range streams {
		if item.URL != "" {
			return item.URL
		}
	}
	return ""
}

// runSession boots the phone, installs the app, and opens the preview pane.
func runSession(ctx context.Context, o opt, run runner, preview func(context.Context, Device) (string, error)) (string, error) {
	raw, err := run(ctx, "xcrun", "simctl", "list", "devices", "available", "-j")
	if err != nil {
		return "", err
	}
	devices, err := ParseDevices(raw)
	if err != nil {
		return "", err
	}
	device, err := Pick(devices, o.Name)
	if err != nil {
		return "", err
	}

	if device.State != "Booted" && device.State != "Booting" {
		if _, err := run(ctx, "xcrun", "simctl", "boot", device.UDID); err != nil {
			return "", err
		}
	}
	if device.State != "Booted" {
		if _, err := run(ctx, "xcrun", "simctl", "bootstatus", device.UDID, "-b"); err != nil {
			return "", err
		}
	}

	app := o.App
	if o.Build {
		if _, err := run(ctx, "xcodebuild",
			"-project", o.Project,
			"-scheme", "lcc",
			"-configuration", "Debug",
			"-destination", "id="+device.UDID,
			"-derivedDataPath", o.Derived,
			"build"); err != nil {
			return "", err
		}
		app = filepath.Join(o.Derived, "Build", "Products", "Debug-iphonesimulator", "lcc.app")
	}
	if app != "" {
		if _, err := run(ctx, "xcrun", "simctl", "install", device.UDID, app); err != nil {
			return "", err
		}
		if _, err := run(ctx, "xcrun", "simctl", "launch", device.UDID, o.Bundle); err != nil {
			return "", err
		}
	}

	url, err := preview(ctx, device)
	if err != nil {
		return "", err
	}
	if url == "" {
		return "", errors.New("simserve returned no preview URL")
	}

	if _, err := run(ctx, "terminal-browser", "open", url, "--split", "right", "--size", "0.45"); err != nil {
		return "", err
	}
	return url, nil
}

func candidate(device Device, name string) bool {
	if device.UDID == "" || device.Name == "" {
		return false
	}
	if name != "" {
		return device.Name == name
	}
	return strings.Contains(device.Name, "iPhone")
}

func better(next, cur Device, name string) bool {
	if name == "" && next.Booted != cur.Booted {
		return next.Booted
	}
	if cmp := cmpVersion(next.Runtime, cur.Runtime); cmp != 0 {
		return cmp > 0
	}
	if name == "" && isPro(next.Name) != isPro(cur.Name) {
		return isPro(next.Name)
	}
	return false
}

func isPro(name string) bool {
	return strings.HasSuffix(name, " Pro")
}

func runtimeOf(key string) string {
	const mark = "iOS-"
	i := strings.LastIndex(key, mark)
	if i < 0 {
		return ""
	}
	return strings.ReplaceAll(key[i+len(mark):], "-", ".")
}

func cmpVersion(a, b string) int {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		ai, bi := 0, 0
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			if ai > bi {
				return 1
			}
			return -1
		}
	}
	return 0
}

func jsonPayload(raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	if raw[0] == '{' || raw[0] == '[' {
		return raw
	}
	obj := bytes.IndexByte(raw, '{')
	arr := bytes.IndexByte(raw, '[')
	i := obj
	if i < 0 || (arr >= 0 && arr < i) {
		i = arr
	}
	if i < 0 {
		return raw
	}
	return raw[i:]
}

func workspace() string {
	if root := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); root != "" {
		return root
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

func defaultApp(root string) string {
	path := filepath.Join(root, "ios", "build", "Build", "Products", "Debug-iphonesimulator", "lcc.app")
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return ""
	}
	return path
}

func urlFile() string {
	return filepath.Join(os.TempDir(), "simserve.url")
}

func simserveBin() (string, error) {
	if path := os.Getenv("SIMSERVE"); path != "" {
		return path, nil
	}
	root := workspace()
	for _, rel := range []string{
		"tools/simserve/target/release/simserve",
		"tools/simserve/target/debug/simserve",
	} {
		path := filepath.Join(root, rel)
		info, err := os.Stat(path)
		if err == nil && !info.IsDir() {
			return path, nil
		}
	}
	if path, err := exec.LookPath("simserve"); err == nil {
		return path, nil
	}
	return "", errors.New("simserve is missing")
}

func liveURL() (string, bool) {
	raw, err := os.ReadFile(urlFile())
	if err != nil {
		return "", false
	}
	url := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		return "", false
	}
	client := http.Client{Timeout: 400 * time.Millisecond}
	resp, err := client.Get(url + "/health")
	if err != nil {
		return "", false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	return url, true
}

// startSimserve returns the Rust preview URL. It reuses a live server.
func startSimserve(_ context.Context, device Device) (string, error) {
	if url, ok := liveURL(); ok {
		return url, nil
	}
	bin, err := simserveBin()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(bin, "--udid", device.UDID)
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	go func() { _, _ = io.Copy(io.Discard, reader) }()
	if err != nil {
		return "", errors.New("simserve returned no preview URL")
	}
	url := strings.TrimSpace(line)
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		return "", errors.New("simserve returned no preview URL")
	}
	return url, nil
}

func execRun(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return out, nil
}
