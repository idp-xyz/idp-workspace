package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"testing"

	"idp-workspace/adapters/blob"
)

// D104: the hourly purge lists the objects of one tenant after another; the address of that request has the tenant's id in its query.
func TestThePurgesLogNamesNoTenant(t *testing.T) {
	const tenant = "0b9f5c1e-5d0c-4c39-9f43-6a1d2f7e8b90"
	s3 := &blob.S3{Endpoint: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}, Bucket: "files", Region: "us-east-1", HTTP: http.DefaultClient}
	var log bytes.Buffer
	purgeExpired(t.Context(), slog.New(slog.NewJSONHandler(&log, nil)), func(ctx context.Context) (int64, error) {
		_, _, err := s3.List(ctx, "files/"+tenant+"/", "")
		return 0, err
	})
	var line map[string]any
	if err := json.Unmarshal(log.Bytes(), &line); err != nil {
		t.Fatalf("not one line: %v: %s", err, log.String())
	}
	if line["msg"] != "purging expired files failed" || line["error"] != "object store get: Get http://127.0.0.1:1: dial tcp 127.0.0.1:1: connect: connection refused" {
		t.Errorf("the log: %s", log.String())
	}
}
