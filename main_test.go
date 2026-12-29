package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if want := (rates{down: 100, up: 1}); err != nil || *got != want {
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
			Z       int    `json:"z_index"`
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
			// The bar can hide an element that is on the same layer as the background.
			if e.ID != "background" && e.Z <= backgroundLayer {
				t.Errorf("element %+v is not above the background", e)
			}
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

func TestCounter(t *testing.T) {
	start := time.Now()
	var c counter
	for _, step := range []struct {
		seconds float64
		in, out uint64
		want    *rates
	}{
		{0, 1000, 1000, nil},                                // only one value is known
		{0.5, 1000, 1000, nil},                              // no change
		{5, 6_251_000, 63_500, &rates{down: 10, up: 0.1}},   // 6.25 MB in 5 s
		{5.5, 6_251_000, 63_500, &rates{down: 10, up: 0.1}}, // the last rates stay
		{6, 10, 10, nil},                                    // the router restarted
		{7, 125_010, 10, &rates{down: 1}},
	} {
		got := c.add(start.Add(time.Duration(step.seconds*float64(time.Second))), step.in, step.out)
		if !same(got, step.want) {
			t.Errorf("after %v s: got %v, want %v", step.seconds, got, step.want)
		}
	}
}

func TestGatewayUplink(t *testing.T) {
	var devices []device
	body := `[{"type":"usw","uplink":{"name":"port1"}},{"type":"udm","uplink":{"name":"eth3"}}]`
	if err := json.Unmarshal([]byte(body), &devices); err != nil {
		t.Fatal(err)
	}
	if got, err := gatewayUplink(devices); err != nil || got != "eth3" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := gatewayUplink(devices[:1]); err == nil {
		t.Error("no gateway must be an error")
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
	got, err := ask("\n\n\n", []string{"", "", "1234"}, saved)
	if want := (config{Router: "r", RouterKey: "k", Bar: "b", BarKey: "1234"}); err != nil || got != want {
		t.Errorf("an empty answer must keep the saved value, got %+v, %v", got, err)
	}
	got, err = ask("\nuser\nbar\n", []string{"key", "password", ""}, config{})
	want := config{Router: defaultRouter, RouterKey: "key", SNMPUser: "user", SNMPPassword: "password", Bar: "bar"}
	if err != nil || got != want {
		t.Errorf("first setup: got %+v, %v", got, err)
	}
	if _, err = ask("\n\nbar\n", []string{"", "", ""}, config{}); err == nil {
		t.Error("an empty UniFi key must be an error")
	}
	if _, err = ask("\nuser\nbar\n", []string{"key", "", ""}, config{}); err == nil {
		t.Error("an SNMP user without a password must be an error")
	}
}

type barRequest struct{ method, target, key, body string }

// fakeBar answers draw requests with status. open tells if the script of the app runs on the bar.
func fakeBar(t *testing.T, status int, open bool) (*busylib.Client, chan barRequest) {
	t.Helper()
	requests := make(chan barRequest, 100)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/api/apps/running" {
			// The bar gives the same answer on the start page of the app, without the script.
			json.NewEncoder(w).Encode(map[string]string{"app_id": appID})
			return
		}
		if r.Method == http.MethodDelete {
			if !open || !strings.Contains(string(body), `["waiting"]`) || !strings.Contains(string(body), appID) {
				w.WriteHeader(http.StatusBadRequest)
			}
			io.WriteString(w, `{}`)
			return
		}
		requests <- barRequest{r.Method, r.URL.String(), r.Header.Get("X-API-Token"), string(body)}
		w.WriteHeader(status)
		io.WriteString(w, `{"result":"OK","install_key":4000000000}`)
	}))
	t.Cleanup(server.Close)
	bar, err := newBar(config{Bar: server.URL, BarKey: "1234"})
	if err != nil {
		t.Fatal(err)
	}
	return bar, requests
}

func TestDrawErrors(t *testing.T) {
	bar, _ := fakeBar(t, http.StatusConflict, true)
	if err := draw(t.Context(), bar, nil, nil); err != nil {
		t.Errorf("a BUSY timer must not be an error, got %v", err)
	}
	bar, _ = fakeBar(t, http.StatusForbidden, true)
	if err := draw(t.Context(), bar, nil, nil); err == nil {
		t.Error("a refused key must be an error")
	}
}

func TestLoopDrawsNewRatesAtOnceAndDoesNotRepeatThem(t *testing.T) {
	bar, requests := fakeBar(t, http.StatusOK, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads := make(chan struct{}, 1000)
	n := 0
	go loop(ctx, func() (*rates, error) {
		n++
		reads <- struct{}{}
		return &rates{down: float64(10 + n/50)}, nil // a new rate after 50 reads
	}, time.Millisecond, bar)
	for range 80 {
		<-reads
	}
	if got := len(requests); got != 2 {
		t.Errorf("got %d draw requests for 2 different rates", got)
	}
}

func TestLoopShowsNoDataAndStops(t *testing.T) {
	bar, requests := fakeBar(t, http.StatusOK, true)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- loop(ctx, func() (*rates, error) { return nil, errors.New("no router") }, time.Millisecond, bar)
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
}

// After Back, the bar shows the start page of the app and still reports the app as running.
func TestLoopDoesNotDrawOverTheStartPage(t *testing.T) {
	bar, requests := fakeBar(t, http.StatusOK, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	err := loop(ctx, func() (*rates, error) {
		if n++; n == 20 {
			cancel()
		}
		return &rates{down: float64(n)}, nil
	}, time.Millisecond, bar)
	if err != nil || len(requests) != 0 {
		t.Errorf("%d draw requests, error %v", len(requests), err)
	}
}

func TestInstallApp(t *testing.T) {
	bar, requests := fakeBar(t, http.StatusOK, true)
	if err := installApp(t.Context(), bar); err != nil {
		t.Fatal(err)
	}
	if quit := <-requests; quit.target != "/api/apps/quit" {
		t.Errorf("the open app must be closed first, got %s", quit.target)
	}
	stage, install := <-requests, <-requests
	if stage.target != "/api/apps/stage" || install.target != "/api/apps/install?install_key=4000000000" {
		t.Errorf("got %s, then %s", stage.target, install.target)
	}
	unzipped, err := gzip.NewReader(strings.NewReader(stage.body))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	archive := tar.NewReader(unzipped)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(archive)
		files[header.Name] = string(data)
	}
	var manifest struct{ ID string }
	if err := json.Unmarshal([]byte(files[appID+"/appmeta/manifest.json"]), &manifest); err != nil || manifest.ID != appID {
		t.Errorf("manifest ID %q, %v", manifest.ID, err)
	}
	// The script and the Go program must agree on these values.
	for _, want := range []string{`"` + appID + `"`, `"waiting"`, fmt.Sprintf("priority: %d,", priority)} {
		if !strings.Contains(files[appID+"/scripts/main.js"], want) {
			t.Errorf("main.js does not contain %s", want)
		}
	}
}
