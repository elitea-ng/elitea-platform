package eliteacore_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// markdownImagesOf answers the two keys of the platform settings response.
func markdownImagesOf(t *testing.T, h *eliteacore.Handler) (any, []any) {
	t.Helper()
	w := httptest.NewRecorder()
	h.PlatformSettings(w, httptest.NewRequest(http.MethodGet, "/", nil))
	assertStatus(t, w, http.StatusOK)
	body := decodeObj(t, w)
	hosts, ok := body["markdown_image_hosts"].([]any)
	if !ok {
		t.Fatalf("markdown_image_hosts = %#v, want a list (always present)", body["markdown_image_hosts"])
	}
	return body["markdown_image_mode"], hosts
}

func loader(settings platformconfig.MarkdownImageSettings, err error) eliteacore.Option {
	return eliteacore.WithMarkdownImagesLoader(func(context.Context) (platformconfig.MarkdownImageSettings, error) {
		return settings, err
	})
}

// TestPlatformSettingsPublishesTheMarkdownImageHostList (ADR-0058 E3.13,
// issue 2658): the effective list is the configured hosts plus the artifact
// hosts in allowlist mode; a deployment with no row is allowlist (issue 3938).
func TestPlatformSettingsPublishesTheMarkdownImageHostList(t *testing.T) {
	artifacts := eliteacore.WithArtifactImageHosts([]string{"bucket.s3.eu-west-1.amazonaws.com"})

	t.Run("no row is allowlist", func(t *testing.T) {
		// No store at all: the section was never saved. Issue 3938: this was
		// open, and outside images loaded on an upgraded deployment.
		mode, hosts := markdownImagesOf(t, eliteacore.NewHandler(nil, artifacts))
		if mode != "allowlist" || !reflect.DeepEqual(hosts, []any{"bucket.s3.eu-west-1.amazonaws.com"}) {
			t.Fatalf("mode %v hosts %v, want allowlist with the artifact hosts only", mode, hosts)
		}
	})

	t.Run("allowlist adds the artifact hosts", func(t *testing.T) {
		stored := platformconfig.MarkdownImageSettingsFromValues(platformconfig.Values{
			"mode": "allowlist", "hosts": []any{"images.example.com", "*.cdn.example.com", "bucket.s3.eu-west-1.amazonaws.com"},
		})
		mode, hosts := markdownImagesOf(t, eliteacore.NewHandler(nil, artifacts, loader(stored, nil)))
		want := []any{"images.example.com", "*.cdn.example.com", "bucket.s3.eu-west-1.amazonaws.com"}
		if mode != "allowlist" || !reflect.DeepEqual(hosts, want) {
			t.Fatalf("mode %v hosts %v, want allowlist %v", mode, hosts, want)
		}
	})

	t.Run("a fresh install lists the artifact hosts only", func(t *testing.T) {
		stored := platformconfig.MarkdownImageSettingsFromValues(platformconfig.Values{"mode": "allowlist", "hosts": []any{}})
		mode, hosts := markdownImagesOf(t, eliteacore.NewHandler(nil, artifacts, loader(stored, nil)))
		if mode != "allowlist" || !reflect.DeepEqual(hosts, []any{"bucket.s3.eu-west-1.amazonaws.com"}) {
			t.Fatalf("mode %v hosts %v", mode, hosts)
		}
	})

	t.Run("open lists no host", func(t *testing.T) {
		stored := platformconfig.MarkdownImageSettingsFromValues(platformconfig.Values{"mode": "open", "hosts": []any{"images.example.com"}})
		mode, hosts := markdownImagesOf(t, eliteacore.NewHandler(nil, artifacts, loader(stored, nil)))
		if mode != "open" || len(hosts) != 0 {
			t.Fatalf("mode %v hosts %v, want open and no host", mode, hosts)
		}
	})

	t.Run("an unreadable store never opens the control", func(t *testing.T) {
		mode, hosts := markdownImagesOf(t, eliteacore.NewHandler(nil, artifacts,
			loader(platformconfig.DefaultMarkdownImageSettings(), errors.New("connection refused"))))
		if mode != "allowlist" || !reflect.DeepEqual(hosts, []any{"bucket.s3.eu-west-1.amazonaws.com"}) {
			t.Fatalf("mode %v hosts %v, want allowlist with the artifact hosts only", mode, hosts)
		}
	})
}
