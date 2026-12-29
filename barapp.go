package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/lxdb/busylib-go"
)

// appID is the ID of the app on the bar. The rates use it as the application name, so the bar
// removes them immediately when the user leaves the app.
const appID = "app.rswanson.network_speed"

//go:embed app
var appFiles embed.FS

// appPackage returns the app as a .tgz file with the directory structure of the bar.
func appPackage() ([]byte, error) {
	var buffer bytes.Buffer
	zipped := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(zipped)
	err := fs.WalkDir(appFiles, "app", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := appID + strings.TrimPrefix(path, "app")
		if entry.IsDir() {
			return archive.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o755})
		}
		data, err := appFiles.ReadFile(path)
		if err != nil {
			return err
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err = archive.Write(data)
		return err
	})
	err = errors.Join(err, archive.Close(), zipped.Close())
	return buffer.Bytes(), err
}

// installApp installs or updates the app on the bar. It closes the app first, because the bar cannot
// replace an open app.
func installApp(ctx context.Context, bar *busylib.Client) error {
	data, err := appPackage()
	if err != nil {
		return err
	}
	open, err := appOpen(ctx, bar)
	if err != nil {
		return err
	}
	if open {
		if _, err := bar.Do(ctx, busylib.Request{Method: http.MethodPost, Path: "apps/quit"}); err != nil {
			return fmt.Errorf("the bar did not close the app: %w", err)
		}
	}
	response, err := bar.Do(ctx, busylib.Request{
		Method: http.MethodPost, Path: "apps/stage", Body: busylib.BytesBody(data, "application/octet-stream"),
	})
	if err != nil {
		return fmt.Errorf("the bar did not accept the app: %w", err)
	}
	var staged struct {
		Key uint64 `json:"install_key"`
	}
	if err := response.DecodeJSON(&staged); err != nil {
		return err
	}
	_, err = bar.Do(ctx, busylib.Request{
		Method: http.MethodPost, Path: "apps/install",
		Query: url.Values{"install_key": {strconv.FormatUint(staged.Key, 10)}},
	})
	if err != nil {
		return fmt.Errorf("the bar did not install the app: %w", err)
	}
	return nil
}

// appOpen reports whether the app has the bar, with its start page or with its script.
func appOpen(ctx context.Context, bar *busylib.Client) (bool, error) {
	response, err := bar.Do(ctx, busylib.Request{Method: http.MethodGet, Path: "apps/running"})
	if hasStatus(err, http.StatusNotFound) {
		return false, nil // no app is open
	}
	if err != nil {
		return false, err
	}
	var running struct {
		ID string `json:"app_id"`
	}
	err = response.DecodeJSON(&running)
	return running.ID == appID, err
}

// takeTurn reports whether the program can draw now. The script of the app draws the "waiting"
// element each second, and takeTurn removes it. appOpen is not sufficient here: it is also true on
// the start page of the app, and rates on that page would hide the menu.
func takeTurn(ctx context.Context, bar *busylib.Client) (bool, error) {
	_, err := bar.Do(ctx, busylib.Request{
		Method: http.MethodDelete, Path: "display/draw",
		Body: busylib.JSONBody(map[string]any{"application_name": appID, "element_ids": []string{"waiting"}}),
	})
	// The bar answers 400 if the element does not exist, and 409 during a BUSY timer.
	if hasStatus(err, http.StatusBadRequest) || hasStatus(err, http.StatusConflict) {
		return false, nil
	}
	return err == nil, err
}

func hasStatus(err error, status int) bool {
	var apiError *busylib.APIError
	return errors.As(err, &apiError) && apiError.StatusCode == status
}
