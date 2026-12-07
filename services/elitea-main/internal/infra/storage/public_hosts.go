package storage

import (
	"net/url"
	"strings"
)

// PublicImageHosts answers the hosts a presigned GET URL of this object store
// names: the "artifact hosts" the clients' markdown image host list adds in
// allowlist mode (ADR-0058 E3.13, issue 2658), so an image the platform
// itself stored still renders. Each is a host, or host:port, in the egresslib
// host grammar.
//
// A host that every tenant of a cloud shares is NEVER answered, because
// allowing it would allow any other tenant's bucket on it too:
//
//   - S3 without S3_ENDPOINT_URL presigns virtual-hosted URLs, so the host is
//     the bucket's own (<bucket>.s3.<region>.amazonaws.com, or
//     .amazonaws.com.cn in a cn- region). A bucket name with a dot is left
//     out: its virtual-hosted name is not covered by the S3 wildcard
//     certificate, so no client loads it over HTTPS. A region of a partition
//     this cannot map (us-iso-*, us-isob-*, eu-isoe-*) is left out too.
//   - S3 with S3_ENDPOINT_URL: the endpoint's host with path-style
//     addressing (S3_FORCE_PATH_STYLE=true, the operator's own store), else
//     <bucket>.<endpoint host>.
//   - S3 with S3_PRESIGN=false hands clients Main's own facade: nothing.
//   - Azure: the account's host (<account>.blob.core.windows.net), or the
//     host of AZURE_STORAGE_ENDPOINT.
//   - GCS signs path-style URLs on storage.googleapis.com, which all tenants
//     share: nothing. With GCS_ENDPOINT (an emulator) its host.
//
// An endpoint's port is kept unless it is the scheme's default (443 for
// https, 80 for http): a browser URL on the default port has no port, and an
// entry with a port matches that port only. An IPv6 endpoint is answered
// only with a port that stays ("[2001:db8::5]:9000"); the host grammar has
// no bare bracketed form.
//
// Nothing answered means images the platform stored load through this
// deployment's own address only, which a client always allows.
func PublicImageHosts(cfg Config) []string {
	switch cfg.Backend {
	case backendS3:
		return s3PublicHosts(cfg.S3)
	case backendAzure:
		if cfg.Azure.Endpoint != "" {
			return endpointHost(cfg.Azure.Endpoint, "")
		}
		if dnsLabel(cfg.Azure.Account) {
			return []string{strings.ToLower(cfg.Azure.Account) + ".blob.core.windows.net"}
		}
	case backendGCS:
		if cfg.GCS.Endpoint != "" {
			return endpointHost(cfg.GCS.Endpoint, "")
		}
	}
	return nil
}

func s3PublicHosts(c S3Config) []string {
	if c.NoPresign {
		return nil
	}
	if c.Endpoint != "" {
		if c.ForcePathStyle {
			return endpointHost(c.Endpoint, "")
		}
		if !dnsLabel(c.Bucket) {
			return nil
		}
		return endpointHost(c.Endpoint, strings.ToLower(c.Bucket)+".")
	}
	region := strings.ToLower(c.Region)
	suffix := s3PartitionSuffix(region)
	if suffix == "" || !dnsLabel(c.Bucket) || !dnsLabel(region) {
		return nil
	}
	return []string{strings.ToLower(c.Bucket) + ".s3." + region + suffix}
}

// s3PartitionSuffix is the domain a presigned URL of region names: the
// China regions (cn-) sign on amazonaws.com.cn, the commercial and GovCloud
// regions on amazonaws.com. The isolated partitions answer "" (not mapped).
func s3PartitionSuffix(region string) string {
	switch {
	case region == "":
		return ""
	case strings.HasPrefix(region, "cn-"):
		return ".amazonaws.com.cn"
	case strings.Contains(region, "-iso"):
		return ""
	default:
		return ".amazonaws.com"
	}
}

// endpointHost is the host (and port) of an endpoint URL, with prefix in
// front of the host name; nothing when the URL has no host.
func endpointHost(endpoint, prefix string) []string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Hostname() == "" {
		return nil
	}
	host := prefix + strings.ToLower(u.Hostname())
	port := u.Port()
	if scheme := strings.ToLower(u.Scheme); scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		port = ""
	}
	if strings.Contains(host, ":") {
		// An IPv6 literal: a bucket prefix cannot apply to it, and without
		// a port it has no form in the host grammar.
		if prefix != "" || port == "" {
			return nil
		}
		return []string{"[" + host + "]:" + port}
	}
	if port != "" {
		host += ":" + port
	}
	return []string{host}
}

// dnsLabel reports whether s is one DNS label: letters, digits and "-", not
// empty, no dot.
func dnsLabel(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isLabelByte(s[i]) {
			return false
		}
	}
	return true
}

// isLabelByte reports whether c may appear in a DNS label: an ASCII letter, a
// digit or "-".
func isLabelByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}
