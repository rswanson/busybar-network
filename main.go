// Command busybar-network shows the live internet download and upload rates on a BUSY Bar.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lxdb/busylib-go"
	"github.com/unpoller/unifi/v6"
	"golang.org/x/term"
)

const (
	apiInterval = 2 * time.Second // time between requests to the UniFi API
	// The router changes the counters every 5 seconds. The time of a change is only known to this precision.
	snmpInterval = time.Second
	// redraw is the time between draw requests if the rates do not change. An alert of another
	// program removes the rates from the bar, so this is also the longest wait after an alert.
	redraw  = 2 * time.Second
	timeout = 5 * time.Second // limit for each HTTP request

	defaultRouter = "192.168.1.1" // the UniFi default
	site          = "default"

	usage = `Usage: busybar-network <command>

  setup    ask for the addresses and keys, test them, save them, install the app on the bar
  install  install or update the app on the bar
  watch    print the router rates and do not use the bar
  run      send the rates to the app on the bar until stopped
`
)

type config struct {
	Router    string `json:"router"`
	RouterKey string `json:"router_key"`
	// SNMP is optional.
	SNMPUser     string `json:"snmp_user,omitempty"`
	SNMPPassword string `json:"snmp_password,omitempty"`
	Bar          string `json:"bar"`
	BarKey       string `json:"bar_key"`
}

func main() {
	log.SetFlags(0) // the systemd journal adds the time
	if len(os.Args) != 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(home, ".config", "busybar-network", "config.json")

	switch os.Args[1] {
	case "setup":
		err = setup(ctx, path)
	case "install":
		err = install(ctx, path)
	case "watch":
		err = watch(ctx, path)
	case "run":
		err = run(ctx, path)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func loadConfig(path string) (config, error) {
	var c config
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, fmt.Errorf("no configuration, run busybar-network setup: %w", err)
	}
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(data, &c)
}

// saveConfig writes a new file that only the owner can read, then replaces the old file.
func saveConfig(path string, c config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "config-*") // CreateTemp uses mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// rateReader returns a function that reads the WAN rates, and the time to wait between two calls.
func rateReader(c config) (func() (*rates, error), time.Duration) {
	if c.SNMPUser != "" {
		return snmpReader(c), snmpInterval
	}
	return apiReader(c), apiInterval
}

func connectUniFi(c config) (*unifi.Unifi, error) {
	// The router has a self-signed certificate, so VerifySSL stays off.
	router, err := unifi.NewUnifi(&unifi.Config{URL: "https://" + c.Router, APIKey: c.RouterKey, Timeout: timeout})
	if err != nil {
		return nil, fmt.Errorf("UniFi API: %w", err)
	}
	return router, nil
}

// apiReader returns a function that reads the WAN rates with the UniFi API. It connects on the first
// call and tries again on the next call after a failure, so the app can start before the router.
func apiReader(c config) func() (*rates, error) {
	var router *unifi.Unifi
	return func() (*rates, error) {
		if router == nil {
			connected, err := connectUniFi(c)
			if err != nil {
				return nil, err
			}
			router = connected
		}
		sites, err := router.GetSites()
		if err != nil {
			return nil, err
		}
		return wanRates(sites)
	}
}

// wanRates returns the rates of the default site. The router reports bytes for each second.
func wanRates(sites []*unifi.Site) (*rates, error) {
	for _, s := range sites {
		if s.Name != site {
			continue
		}
		for _, health := range s.Health {
			if health.Subsystem == "wan" {
				return &rates{down: health.RxBytesR.Val * 8 / 1e6, up: health.TxBytesR.Val * 8 / 1e6}, nil
			}
		}
	}
	return nil, errors.New("the router gave no WAN data")
}

func newBar(c config) (*busylib.Client, error) {
	return busylib.NewClient(
		busylib.WithBaseURL(c.Bar),
		busylib.WithLocalAccessToken(c.BarKey),
		busylib.WithTimeout(timeout),
		// Without this, the client keeps the first API version and a bar update can cause errors.
		busylib.WithVersionNegotiation(busylib.VersionNegotiationDisabled),
	)
}

func draw(ctx context.Context, bar *busylib.Client, current *rates, history []*rates) error {
	err := bar.Display().Draw(ctx, buildFrame(current, history))
	if hasStatus(err, http.StatusConflict) {
		return nil // a BUSY timer or an alert has the display
	}
	return err
}

// setup asks for each value. An empty answer keeps the saved value, because UniFi shows an API key only one time.
func setup(ctx context.Context, path string) error {
	saved, err := loadConfig(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	c, err := askConfig(bufio.NewReader(os.Stdin), readHidden, saved)
	if err != nil {
		return err
	}
	current, err := apiReader(c)()
	if err == nil && c.SNMPUser != "" {
		_, err = snmpReader(c)()
	}
	if err != nil {
		return fmt.Errorf("the router test failed, nothing was saved: %w", err)
	}
	fmt.Printf("Router OK: %.2f Mbps down, %.2f Mbps up\n", current.down, current.up)
	bar, err := newBar(c)
	if err == nil {
		err = installApp(ctx, bar)
	}
	if err != nil {
		return fmt.Errorf("the bar test failed, nothing was saved: %w", err)
	}
	if err := saveConfig(path, c); err != nil {
		return err
	}
	fmt.Println("Bar OK, app installed. Saved to", path)
	return nil
}

func install(ctx context.Context, path string) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	bar, err := newBar(c)
	if err != nil {
		return err
	}
	if err := installApp(ctx, bar); err != nil {
		return err
	}
	fmt.Println("App installed. Open Apps > Network speed on the bar.")
	return nil
}

func readHidden() (string, error) {
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	return string(value), err
}

func askConfig(input *bufio.Reader, hidden func() (string, error), saved config) (config, error) {
	c := saved
	if c.Router == "" {
		c.Router = defaultRouter
	}
	readLine := func() (string, error) { return input.ReadString('\n') }
	for _, question := range []struct {
		prompt string
		value  *string
		secret bool
	}{
		{"Router address", &c.Router, false},
		{"UniFi API key", &c.RouterKey, true},
		{"SNMP user name, optional", &c.SNMPUser, false},
		{"SNMP password, optional", &c.SNMPPassword, true},
		{"BUSY Bar address", &c.Bar, false},
		{"BUSY Bar access key", &c.BarKey, true},
	} {
		read, hint := readLine, *question.value
		if question.secret {
			read = hidden
			if hint != "" {
				hint = "saved"
			} else {
				hint = "none"
			}
		}
		if hint != "" {
			hint = " [" + hint + "]"
		}
		fmt.Printf("%s%s: ", question.prompt, hint)
		answer, err := read()
		if err != nil {
			return c, err
		}
		if answer = strings.TrimSpace(answer); answer != "" {
			*question.value = answer
		}
	}
	if c.RouterKey == "" || c.Bar == "" {
		return c, errors.New("the UniFi API key and the BUSY Bar address are necessary; nothing was saved")
	}
	if (c.SNMPUser == "") != (c.SNMPPassword == "") {
		return c, errors.New("SNMP needs a user name and a password; nothing was saved")
	}
	return c, nil
}

func watch(ctx context.Context, path string) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	read, interval := rateReader(c)
	var last *rates
	for {
		current, err := read()
		if err != nil {
			return err
		}
		if current != nil && !same(current, last) {
			fmt.Printf("%s  down %8.2f  up %8.2f Mbps\n", time.Now().Format(time.TimeOnly), current.down, current.up)
			last = current
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func run(ctx context.Context, path string) error {
	c, err := loadConfig(path)
	if err != nil {
		return err
	}
	bar, err := newBar(c)
	if err != nil {
		return err
	}
	log.Print("Started")
	read, interval := rateReader(c)
	return loop(ctx, read, interval, bar)
}

// loop reads the rates until ctx ends. It uses the display only while the user has the app open on
// the bar. The history also grows while the app is closed, so the graph is complete at the start.
func loop(ctx context.Context, read func() (*rates, error), interval time.Duration, bar *busylib.Client) error {
	failed := map[string]bool{}
	// report logs a problem one time when it starts and one time when it ends.
	report := func(name string, err error) {
		if err != nil && !failed[name] {
			log.Printf("%s: %v", name, err)
		} else if err == nil && failed[name] {
			log.Printf("%s: OK again", name)
		}
		failed[name] = err != nil
	}

	var history []*rates
	var drawn time.Time
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		current, err := read()
		report("router", err)
		if len(history) == 0 || !same(current, history[len(history)-1]) {
			history = append(history, current)
			history = history[max(0, len(history)-graphWidth):]
			drawn = time.Time{}
		}
		if time.Since(drawn) >= redraw {
			turn, err := takeTurn(ctx, bar)
			if turn {
				err = draw(ctx, bar, current, history)
				drawn = time.Now()
			}
			if ctx.Err() == nil {
				report("bar", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil // the bar removes the rates after the expiry time
		case <-ticker.C:
		}
	}
}

// same reports whether a and b are the same reading. The router repeats a reading until it has a new one.
func same(a, b *rates) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}
