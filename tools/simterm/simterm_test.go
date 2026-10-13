package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("SIMTERM_RUN") == "1" {
		os.Exit(realMain(os.Args[1:]))
	}
	os.Exit(m.Run())
}

const twoPhones = `{
  "devices": {
    "com.apple.CoreSimulator.SimRuntime.iOS-18-6": [
      {"udid":"old","name":"iPhone 16 Pro","state":"Shutdown","isAvailable":true}
    ],
    "com.apple.CoreSimulator.SimRuntime.iOS-27-0": [
      {"udid":"max","name":"iPhone 18 Pro Max","state":"Shutdown","isAvailable":true},
      {"udid":"pro","name":"iPhone 18 Pro","state":"Shutdown","isAvailable":true},
      {"udid":"gone","name":"iPhone 18 Pro","state":"Shutdown","isAvailable":false}
    ]
  }
}`

func TestPickNewestPro(t *testing.T) {
	devices, err := ParseDevices([]byte(twoPhones))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Pick(devices, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.UDID != "pro" || got.Runtime != "27.0" || got.Name != "iPhone 18 Pro" {
		t.Fatalf("pick = %+v", got)
	}
}

func TestPickBootedWins(t *testing.T) {
	raw := strings.Replace(twoPhones, `"udid":"old","name":"iPhone 16 Pro","state":"Shutdown"`, `"udid":"old","name":"iPhone 16 Pro","state":"Booted"`, 1)
	devices, err := ParseDevices([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Pick(devices, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.UDID != "old" || !got.Booted {
		t.Fatalf("pick = %+v", got)
	}
}

func TestPickNamedPhone(t *testing.T) {
	devices, err := ParseDevices([]byte(twoPhones))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Pick(devices, "iPhone 18 Pro Max")
	if err != nil {
		t.Fatal(err)
	}
	if got.UDID != "max" {
		t.Fatalf("pick = %+v", got)
	}
}

func TestPickNoPhone(t *testing.T) {
	_, err := Pick(nil, "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestParseStreamsObjectAndList(t *testing.T) {
	one, err := ParseStreams([]byte(`{"url":"http://127.0.0.1:3200","device":"iPhone 18 Pro"}`))
	if err != nil || PreviewURL(one) != "http://127.0.0.1:3200" {
		t.Fatalf("object: %v %+v", err, one)
	}
	list, err := ParseStreams([]byte(`[{"url":""},{"url":"http://127.0.0.1:3201"}]`))
	if err != nil || PreviewURL(list) != "http://127.0.0.1:3201" {
		t.Fatalf("list: %v %+v", err, list)
	}
	if _, err := ParseStreams([]byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	if PreviewURL(nil) != "" {
		t.Fatal("empty preview")
	}
}

func TestParseNeverPanics(t *testing.T) {
	payloads := [][]byte{
		nil,
		{},
		[]byte(`{`),
		[]byte(`[]`),
		[]byte(`{"devices":null}`),
		[]byte(`{"devices":{"x":null}}`),
		[]byte(`{"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-27-0":[null,{"udid":1}]}}`),
		[]byte(`{"url":1}`),
		[]byte(`{"url":""}`),
		bytes.Repeat([]byte("n"), 2<<20),
	}
	for _, raw := range payloads {
		func() {
			defer func() {
				if recover() != nil {
					t.Fatalf("panic on %q", raw)
				}
			}()
			_, _ = ParseDevices(raw)
			_, _ = ParseStreams(raw)
		}()
	}
}

func TestRunBootsInstallsAndOpens(t *testing.T) {
	var calls []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch {
		case strings.Contains(strings.Join(args, " "), "list devices"):
			return []byte(twoPhones), nil
		case strings.Contains(strings.Join(args, " "), "--list"):
			return []byte(`[]`), nil
		case strings.Contains(strings.Join(args, " "), "--detach"):
			return []byte(`{"url":"http://127.0.0.1:3200"}`), nil
		default:
			return nil, nil
		}
	}
	preview := func(_ context.Context, device Device) (string, error) {
		calls = append(calls, "simserve "+device.UDID)
		return "http://127.0.0.1:3199", nil
	}
	url, err := runSession(context.Background(), opt{
		App:    "/tmp/lcc.app",
		Bundle: "lcc.live",
	}, run, preview)
	if err != nil {
		t.Fatal(err)
	}
	if url != "http://127.0.0.1:3199" {
		t.Fatalf("url %s", url)
	}
	want := []string{
		"xcrun simctl list devices available -j",
		"xcrun simctl boot pro",
		"xcrun simctl bootstatus pro -b",
		"xcrun simctl install pro /tmp/lcc.app",
		"xcrun simctl launch pro lcc.live",
		"simserve pro",
		"terminal-browser open http://127.0.0.1:3199 --split right --size 0.45",
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
}

func TestRunSkipsBootWhenAlreadyUp(t *testing.T) {
	raw := strings.Replace(twoPhones, `"udid":"pro","name":"iPhone 18 Pro","state":"Shutdown"`, `"udid":"pro","name":"iPhone 18 Pro","state":"Booted"`, 1)
	var calls []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if strings.Contains(strings.Join(args, " "), "list devices") {
			return []byte(raw), nil
		}
		return nil, nil
	}
	preview := func(_ context.Context, device Device) (string, error) {
		calls = append(calls, "simserve "+device.UDID)
		return "http://127.0.0.1:3199", nil
	}
	if _, err := runSession(context.Background(), opt{Bundle: "lcc.live"}, run, preview); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(calls, "\n")
	if strings.Contains(got, "boot ") || strings.Contains(got, "--detach") || strings.Contains(got, "install ") {
		t.Fatalf("calls:\n%s", got)
	}
	if !strings.Contains(got, "simserve pro") || !strings.Contains(got, "terminal-browser open http://127.0.0.1:3199") {
		t.Fatalf("calls:\n%s", got)
	}
}

func TestCLIDevicesFile(t *testing.T) {
	if os.Getenv("SIMTERM_RUN") == "1" {
		t.Fatal("child entered the test")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "devices.json")
	if err := os.WriteFile(path, []byte(twoPhones), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-devices", path)
	cmd.Env = append(os.Environ(), "SIMTERM_RUN=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.TrimSpace(string(out)) != "pro\tiPhone 18 Pro\t27.0" {
		t.Fatalf("out %q", out)
	}
}
