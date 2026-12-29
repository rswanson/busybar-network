package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lxdb/busylib-go"
	"github.com/unpoller/unifi/v6"
)

func TestFormatRate(t *testing.T) {
	for _, test := range []struct {
		mbps float64
		want string
	}{
		{0, "0 Kb"}, {0.0843, "84 Kb"}, {0.9994, "999 Kb"}, {0.9996, "1.00 Mb"},
		{3.14, "3.14 Mb"}, {9.996, "10.0 Mb"}, {99.94, "99.9 Mb"}, {99.96, "100 Mb"},
		{934.4, "934 Mb"}, {999.6, "1.00 Gb"}, {2345, "2.35 Gb"},
	} {
		value, unit := formatRate(test.mbps)
		if got := value + " " + unit; got != test.want {
			t.Errorf("formatRate(%v) = %q, want %q", test.mbps, got, test.want)
		}
	}
}

func TestWanRates(t *testing.T) {
	var sites []*unifi.Site
	body := `[{"name":"other","health":[{"subsystem":"wan","rx_bytes-r":9,"tx_bytes-r":9}]},
		{"name":"default","health":[{"subsystem":"wlan","rx_bytes-r":1,"tx_bytes-r":2},
		{"subsystem":"wan","rx_bytes-r":12500000,"tx_bytes-r":125000}]}]`
	if err := json.Unmarshal([]byte(body), &sites); err != nil {
		t.Fatal(err)
	}
	got, err := wanRates(sites)
	if want := (rates{down: 100, up: 1}); err != nil || got != want {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
	if _, err := wanRates(nil); err == nil {
		t.Error("no WAN data must be an error")
	}
}

func texts(t *testing.T, current *rates) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, element := range buildFrame(current, nil).Elements {
		if e, ok := element.(busylib.TextElement); ok {
			got[e.ID] = e.Text
			// Seen on the BUSY Bar emulator: 2 blank rows, then 7 rows for a digit.
			if strings.HasSuffix(e.ID, "-value") && *e.Y+2+7 > displayHeight {
				t.Errorf("%s is cut off", e.ID)
			}
		}
	}
	return got
}

func TestFrameText(t *testing.T) {
	got := texts(t, &rates{down: 934.4, up: 0.3})
	if got["down-value"] != "934" || got["down-unit"] != "Mb" || got["up-value"] != "300" || got["up-unit"] != "Kb" {
		t.Errorf("got %v", got)
	}
	if got = texts(t, nil); got["down-value"] != "--" || got["up-value"] != "--" {
		t.Errorf("no data must not show a number, got %v", got)
	}
}

func TestFrameIsValidAndExpires(t *testing.T) {
	var full []*rates
	for i := range graphWidth {
		full = append(full, &rates{down: float64(i)})
	}
	for _, history := range [][]*rates{nil, full} {
		frame := buildFrame(&rates{down: 1, up: 2}, history)
		if err := frame.Validate(); err != nil {
			t.Error(err)
		}
		data, err := json.Marshal(frame.Elements)
		if err != nil {
			t.Fatal(err)
		}
		var elements []struct {
			ID      string `json:"id"`
			Timeout int    `json:"timeout"`
		}
		if err := json.Unmarshal(data, &elements); err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, e := range elements {
			if ids[e.ID] || e.Timeout != expiry {
				t.Errorf("element %+v has a repeated ID or no expiry", e)
			}
			ids[e.ID] = true
		}
	}
}

func TestGraph(t *testing.T) {
	heights := func(history ...*rates) []int {
		var got []int
		for i, element := range graph(history) {
			e := element.(busylib.RectangleElement)
			if *e.X != graphX+i || *e.X >= 72 || *e.Y+e.Height != displayHeight {
				t.Errorf("column %d is at the wrong position", i)
			}
			got = append(got, e.Height)
		}
		if len(got) != graphWidth {
			t.Fatalf("got %d columns, want %d", len(got), graphWidth)
		}
		return got[graphWidth-3:]
	}
	for name, test := range map[string]struct{ got, want []int }{
		"newest at the right, peak at full height": {heights(&rates{down: 100}, &rates{down: 50}), []int{1, 16, 8}},
		"idle traffic stays low":                   {heights(&rates{down: 0.05}), []int{1, 1, 1}},
		"missing data is a gap":                    {heights(&rates{down: 10}, nil, &rates{down: 10}), []int{16, 1, 16}},
	} {
		for i := range test.want {
			if test.got[i] != test.want[i] {
				t.Errorf("%s: got %v, want %v", name, test.got, test.want)
				break
			}
		}
	}
}

func TestRecord(t *testing.T) {
	var history []*rates
	for _, r := range []*rates{{down: 1}, {down: 1}, nil, nil, {down: 1}} {
		history = record(history, r)
	}
	if len(history) != 3 {
		t.Errorf("repeated values must not add columns, got %d", len(history))
	}
	for i := range 100 {
		history = record(history, &rates{down: float64(i)})
	}
	if len(history) != graphWidth || history[graphWidth-1].down != 99 {
		t.Errorf("history must keep the newest %d values", graphWidth)
	}
}

func TestConfigIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	if _, err := loadConfig(path); err == nil || !strings.Contains(err.Error(), "setup") {
		t.Errorf("a missing file must tell the user to run setup, got %v", err)
	}
	want := config{Router: "r", RouterKey: "k", Bar: "b", BarKey: "1234"}
	if err := saveConfig(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	if got, err := loadConfig(path); err != nil || got != want {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestSetupAnswers(t *testing.T) {
	ask := func(visible string, hidden []string, saved config) (config, error) {
		return askConfig(bufio.NewReader(strings.NewReader(visible)), func() (string, error) {
			answer := hidden[0]
			hidden = hidden[1:]
			return answer, nil
		}, saved)
	}
	saved := config{Router: "r", RouterKey: "k", Bar: "b"}
	got, err := ask("\n\n", []string{"", "1234"}, saved)
	if want := (config{Router: "r", RouterKey: "k", Bar: "b", BarKey: "1234"}); err != nil || got != want {
		t.Errorf("an empty answer must keep the saved value, got %+v, %v", got, err)
	}
	got, err = ask("\nbar\n", []string{"key", ""}, config{})
	if want := (config{Router: defaultRouter, RouterKey: "key", Bar: "bar"}); err != nil || got != want {
		t.Errorf("first setup: got %+v, %v", got, err)
	}
	if _, err = ask("\nbar\n", []string{"", ""}, config{}); err == nil {
		t.Error("an empty UniFi key must be an error")
	}
}

type barRequest struct{ method, target, key, body string }

func fakeBar(t *testing.T, status int) (*busylib.Client, chan barRequest) {
	t.Helper()
	requests := make(chan barRequest, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- barRequest{r.Method, r.URL.String(), r.Header.Get("X-API-Token"), string(body)}
		w.WriteHeader(status)
		io.WriteString(w, `{"result":"OK"}`)
	}))
	t.Cleanup(server.Close)
	bar, err := newBar(config{Bar: server.URL, BarKey: "1234"})
	if err != nil {
		t.Fatal(err)
	}
	return bar, requests
}

func TestDrawErrors(t *testing.T) {
	bar, _ := fakeBar(t, http.StatusConflict)
	if err := draw(t.Context(), bar, nil, nil); err != nil {
		t.Errorf("a BUSY timer must not be an error, got %v", err)
	}
	bar, _ = fakeBar(t, http.StatusForbidden)
	if err := draw(t.Context(), bar, nil, nil); err == nil {
		t.Error("a refused key must be an error")
	}
}

func TestLoopShowsNoDataAndClearsAtTheEnd(t *testing.T) {
	bar, requests := fakeBar(t, http.StatusOK)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- loop(ctx, func() (rates, error) { return rates{}, errors.New("no router") }, bar)
	}()
	first := <-requests
	if first.method != http.MethodPost || first.key != "1234" || !strings.Contains(first.body, `"--"`) {
		t.Errorf("first request: %+v", first)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the loop did not stop")
	}
	last := <-requests
	if last.method != http.MethodDelete || last.target != "/api/display/draw?application_name=network-speed" {
		t.Errorf("last request: %+v", last)
	}
}
