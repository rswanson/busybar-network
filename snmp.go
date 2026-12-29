package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gosnmp/gosnmp"
	"github.com/unpoller/unifi/v6"
)

const (
	oidName = ".1.3.6.1.2.1.31.1.1.1.1"  // ifName
	oidIn   = ".1.3.6.1.2.1.31.1.1.1.6"  // ifHCInOctets
	oidOut  = ".1.3.6.1.2.1.31.1.1.1.10" // ifHCOutOctets

	// stalled is the time without a counter change after which the internet port is looked up again.
	stalled = 15 * time.Second
)

// counter calculates rates from the byte counters of an interface.
type counter struct {
	at      time.Time // time of the last change
	in, out uint64
	current *rates
}

// add returns the rates between the last two changes of the counters, or nil if they are not known yet.
func (c *counter) add(now time.Time, in, out uint64) *rates {
	switch {
	case c.at.IsZero() || in < c.in || out < c.out: // the first values, or the router restarted
		*c = counter{at: now, in: in, out: out}
	case in != c.in || out != c.out:
		seconds := now.Sub(c.at).Seconds()
		current := &rates{
			down: float64(in-c.in) * 8 / 1e6 / seconds,
			up:   float64(out-c.out) * 8 / 1e6 / seconds,
		}
		*c = counter{at: now, in: in, out: out, current: current}
	}
	return c.current
}

// snmpReader returns a function that reads the WAN rates with SNMP. It connects on the first call
// and again after a failure. It returns nil rates until the counters have changed one time.
func snmpReader(c config) func() (*rates, error) {
	var client *gosnmp.GoSNMP
	var index string
	var bytes counter
	reset := func() {
		if client != nil {
			client.Conn.Close()
		}
		client, bytes = nil, counter{}
	}
	return func() (*rates, error) {
		if client == nil {
			name, err := wanInterface(c)
			if err != nil {
				return nil, err
			}
			if client, index, err = connectSNMP(c, name); err != nil {
				client = nil
				return nil, err
			}
		}
		result, err := client.Get([]string{oidIn + index, oidOut + index})
		if err != nil {
			reset()
			return nil, fmt.Errorf("SNMP: %w", err)
		}
		for _, v := range result.Variables {
			if v.Type != gosnmp.Counter64 {
				reset()
				return nil, errors.New("SNMP: the router gave no counters for the internet port")
			}
		}
		now := time.Now()
		current := bytes.add(now, gosnmp.ToBigInt(result.Variables[0].Value).Uint64(),
			gosnmp.ToBigInt(result.Variables[1].Value).Uint64())
		if now.Sub(bytes.at) > stalled {
			reset() // the router possibly uses a different internet port now
			return &rates{}, nil
		}
		return current, nil
	}
}

// connectSNMP returns a client and the index of the interface, in the form ".12".
func connectSNMP(c config, name string) (*gosnmp.GoSNMP, string, error) {
	client := &gosnmp.GoSNMP{
		Target: c.Router, Port: 161, Version: gosnmp.Version3, Timeout: 2 * time.Second, Retries: 1,
		MaxRepetitions: 20, SecurityModel: gosnmp.UserSecurityModel, MsgFlags: gosnmp.AuthPriv,
		// UniFi uses SHA and AES, with one password for both.
		SecurityParameters: &gosnmp.UsmSecurityParameters{
			UserName:                 c.SNMPUser,
			AuthenticationProtocol:   gosnmp.SHA,
			AuthenticationPassphrase: c.SNMPPassword,
			PrivacyProtocol:          gosnmp.AES,
			PrivacyPassphrase:        c.SNMPPassword,
		},
	}
	if err := client.Connect(); err != nil {
		return nil, "", fmt.Errorf("SNMP: %w", err)
	}
	names, err := client.BulkWalkAll(oidName)
	if err != nil {
		client.Conn.Close()
		return nil, "", fmt.Errorf("SNMP: %w", err)
	}
	for _, v := range names {
		if value, ok := v.Value.([]byte); ok && string(value) == name {
			return client, strings.TrimPrefix(v.Name, oidName), nil
		}
	}
	client.Conn.Close()
	return nil, "", fmt.Errorf("SNMP: the router has no interface with the name %q", name)
}

type device struct {
	Type   string `json:"type"`
	Uplink struct {
		Name string `json:"name"`
	} `json:"uplink"`
}

// wanInterface asks UniFi for the name of the internet port, for example "eth3".
func wanInterface(c config) (string, error) {
	router, err := connectUniFi(c)
	if err != nil {
		return "", err
	}
	var response struct {
		Data []device `json:"data"`
	}
	if err := router.GetData(fmt.Sprintf(unifi.APIDevicePath, site), &response); err != nil {
		return "", err
	}
	return gatewayUplink(response.Data)
}

func gatewayUplink(devices []device) (string, error) {
	for _, d := range devices {
		switch d.Type {
		case "udm", "ugw", "uxg":
			if d.Uplink.Name != "" {
				return d.Uplink.Name, nil
			}
		}
	}
	return "", errors.New("the router did not give the name of the internet port")
}
