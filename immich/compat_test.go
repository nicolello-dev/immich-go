package immich

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/simulot/immich-go/internal/assets"
)

func newTestClient(t *testing.T, server *httptest.Server, version string) *ImmichClient {
	t.Helper()
	ic, err := NewImmichClient(server.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	if version != "" {
		ic.serverVersion = semver.MustParse(version)
	}
	return ic
}

func TestUpdateAssetUsesVersionedHTTPMethod(t *testing.T) {
	for _, tc := range []struct {
		version string
		method  string
	}{
		{version: "2.6.0", method: http.MethodPut},
		{version: "3.4.3", method: http.MethodPut},
		{version: "4.0.1", method: http.MethodPatch},
	} {
		t.Run(tc.version, func(t *testing.T) {
			var method, contentType string
			var body []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method = r.Method
				contentType = r.Header.Get("Content-Type")
				body, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"asset-id"}`))
			}))
			defer server.Close()

			ic := newTestClient(t, server, tc.version)
			if _, err := ic.UpdateAsset(context.Background(), "asset-id", UpdAssetField{Description: "updated"}); err != nil {
				t.Fatal(err)
			}
			if method != tc.method {
				t.Fatalf("method = %s, want %s", method, tc.method)
			}
			if contentType != "application/json" {
				t.Fatalf("content type = %q, want application/json", contentType)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			if payload["description"] != "updated" {
				t.Fatalf("unexpected payload: %s", body)
			}
		})
	}
}

func TestUpdateAssetsNotImplementedOnV4(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	ic := newTestClient(t, server, "4.0.1")
	err := ic.UpdateAssets(context.Background(), []string{"a"}, true, true, 1, 2, false, "")
	if err == nil || !strings.Contains(err.Error(), "not implemented") {
		t.Fatalf("error = %v, want not implemented error", err)
	}
	if called {
		t.Fatal("v4 bulk update must fail before making a request")
	}
}

func TestSearchMetadataUsesPagePaginationOnAllServerVersions(t *testing.T) {
	for _, version := range []string{"2.6.0", "3.4.3", "4.0.1"} {
		t.Run(version, func(t *testing.T) {
			type requestPayload struct {
				Page int `json:"page"`
				Size int `json:"size"`
			}
			var requests []requestPayload
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload requestPayload
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode request: %v", err)
				}
				requests = append(requests, payload)
				w.Header().Set("Content-Type", "application/json")
				if len(requests) == 1 {
					_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"a"}],"nextPage":"2","nextCursor":null}}`))
					return
				}
				_, _ = w.Write([]byte(`{"assets":{"items":[{"id":"b"}],"nextPage":null,"nextCursor":null}}`))
			}))
			defer server.Close()

			ic := newTestClient(t, server, version)
			var ids []string
			err := ic.callSearchMetadata(context.Background(), &SearchMetadataQuery{}, func(asset *Asset) error {
				ids = append(ids, asset.ID)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(ids, ",") != "a,b" {
				t.Fatalf("ids = %v, want [a b]", ids)
			}
			if len(requests) != 2 {
				t.Fatalf("requests = %d, want 2", len(requests))
			}
			if requests[0].Page != 1 || requests[1].Page != 2 {
				t.Fatalf("pages = [%d %d], want [1 2]", requests[0].Page, requests[1].Page)
			}
			if requests[0].Size != 1000 || requests[1].Size != 1000 {
				t.Fatalf("sizes = [%d %d], want [1000 1000]", requests[0].Size, requests[1].Size)
			}
		})
	}
}

func TestLegacyAssetResponseFieldsArePreserved(t *testing.T) {
	payload := []byte(`{
		"id": "asset-id",
		"deviceAssetId": "photo.jpg-123",
		"deviceId": "legacy-device",
		"resized": true
	}`)

	var asset Asset
	if err := json.Unmarshal(payload, &asset); err != nil {
		t.Fatal(err)
	}
	if asset.DeviceAssetID != "photo.jpg-123" {
		t.Errorf("deviceAssetId = %q, want photo.jpg-123", asset.DeviceAssetID)
	}
	if asset.DeviceID != "legacy-device" {
		t.Errorf("deviceId = %q, want legacy-device", asset.DeviceID)
	}
	if !asset.Resized {
		t.Error("resized = false, want true")
	}
}

func TestPrepareCallValuesByServerVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "photo.jpg")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}

	legacyFields := []string{"deviceAssetId", "deviceId", "assetType", "fileExtension", "isReadOnly"}
	for _, tc := range []struct {
		version    string
		wantLegacy bool
	}{
		{version: "2.6.0", wantLegacy: true},
		{version: "3.4.3", wantLegacy: true},
		{version: "4.0.1", wantLegacy: false},
	} {
		t.Run(tc.version, func(t *testing.T) {
			ic := &ImmichClient{DeviceUUID: "device"}
			ic.serverVersion = semver.MustParse(tc.version)
			values := ic.prepareCallValues(&assets.Asset{
				OriginalFileName: "photo.jpg",
				Favorite:         true,
			}, info, ".jpg", "image")
			for _, field := range legacyFields {
				_, present := values[field]
				if present != tc.wantLegacy {
					t.Errorf("field %q present = %v, want %v", field, present, tc.wantLegacy)
				}
			}
			for _, field := range []string{"fileCreatedAt", "fileModifiedAt", "isFavorite", "duration", "visibility"} {
				if _, present := values[field]; !present {
					t.Errorf("expected field %q", field)
				}
			}
		})
	}
}

func TestUpdateAssetMapsArchiveToVisibilityOnV4(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&payload)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"asset-id"}`))
	}))
	defer server.Close()

	ic := newTestClient(t, server, "4.0.1")
	if _, err := ic.UpdateAsset(context.Background(), "asset-id", UpdAssetField{IsArchived: true}); err != nil {
		t.Fatal(err)
	}
	if payload["visibility"] != "archive" {
		t.Fatalf("visibility = %v, want archive", payload["visibility"])
	}
	if _, exists := payload["isArchived"]; exists {
		t.Fatalf("v4 payload must not contain isArchived: %v", payload)
	}
}

func TestSupportedMajorVersion(t *testing.T) {
	for _, tc := range []struct {
		version string
		wantErr string
	}{
		{version: "", wantErr: "unknown"},
		{version: "1.0.0", wantErr: "unsupported"},
		{version: "2.6.0"},
		{version: "3.4.3"},
		{version: "4.0.1"},
		{version: "5.0.0", wantErr: "unsupported"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			ic := &ImmichClient{}
			if tc.version != "" {
				ic.serverVersion = semver.MustParse(tc.version)
			}
			_, err := ic.supportedMajorVersion()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestGetAboutInfoRejectsUnsupportedVersion(t *testing.T) {
	for _, version := range []string{"v1.0.0", "v5.0.0"} {
		t.Run(version, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"version":"` + version + `"}`))
			}))
			defer server.Close()

			ic := newTestClient(t, server, "")
			if _, err := ic.GetAboutInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("error = %v, want unsupported version error", err)
			}
		})
	}
}
