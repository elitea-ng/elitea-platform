package storage

import (
	"reflect"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
)

// The artifact hosts of the markdown image host list (ADR-0058 E3.13): the
// host a presigned URL names, and never a host every tenant of a cloud
// shares.
func TestPublicImageHosts(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg  Config
		want []string
	}{
		{"aws virtual-hosted", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea-artifacts", Region: "eu-west-1"}},
			[]string{"elitea-artifacts.s3.eu-west-1.amazonaws.com"}},
		{"aws path style is still virtual without an endpoint", Config{Backend: backendS3, S3: S3Config{Bucket: "Elitea", Region: "us-east-1", ForcePathStyle: true}},
			[]string{"elitea.s3.us-east-1.amazonaws.com"}},
		{"aws china region", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Region: "cn-north-1"}},
			[]string{"elitea.s3.cn-north-1.amazonaws.com.cn"}},
		{"aws govcloud region", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Region: "us-gov-west-1"}},
			[]string{"elitea.s3.us-gov-west-1.amazonaws.com"}},
		{"aws isolated partition", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Region: "us-iso-east-1"}}, nil},
		{"aws no region", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea"}}, nil},
		{"aws bucket with a dot", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea.artifacts", Region: "eu-west-1"}}, nil},
		{"aws no presign", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Region: "eu-west-1", NoPresign: true}}, nil},
		{"minio path style", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "https://Files.Example.com:9000", ForcePathStyle: true}},
			[]string{"files.example.com:9000"}},
		{"endpoint virtual-hosted", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "https://s3.example.com"}},
			[]string{"elitea.s3.example.com"}},
		{"endpoint on the https default port", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "https://minio.example.com:443", ForcePathStyle: true}},
			[]string{"minio.example.com"}},
		{"endpoint on the http default port", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "http://minio.example.com:80", ForcePathStyle: true}},
			[]string{"minio.example.com"}},
		{"endpoint on 443 over http keeps it", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "http://minio.example.com:443", ForcePathStyle: true}},
			[]string{"minio.example.com:443"}},
		{"endpoint without a host", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "not a url", ForcePathStyle: true}}, nil},
		{"ipv6 endpoint", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "http://[2001:db8::5]:9000", ForcePathStyle: true}},
			[]string{"[2001:db8::5]:9000"}},
		{"ipv6 endpoint without a port", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "http://[2001:db8::5]", ForcePathStyle: true}}, nil},
		{"ipv6 endpoint on the default port", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "https://[2001:db8::5]:443", ForcePathStyle: true}}, nil},
		{"ipv6 endpoint virtual-hosted", Config{Backend: backendS3, S3: S3Config{Bucket: "elitea", Endpoint: "http://[2001:db8::5]:9000"}}, nil},
		{"azure account", Config{Backend: backendAzure, Azure: AzureConfig{Account: "EliteaStore"}},
			[]string{"eliteastore.blob.core.windows.net"}},
		{"azure endpoint", Config{Backend: backendAzure, Azure: AzureConfig{Account: "devstoreaccount1", Endpoint: "http://azurite:10000/devstoreaccount1"}},
			[]string{"azurite:10000"}},
		{"gcs shares its host", Config{Backend: backendGCS, GCS: GCSConfig{Bucket: "elitea"}}, nil},
		{"gcs emulator", Config{Backend: backendGCS, GCS: GCSConfig{Bucket: "elitea", Endpoint: "http://gcs:4443/storage/v1/"}},
			[]string{"gcs:4443"}},
		{"no backend", Config{}, nil},
	} {
		got := PublicImageHosts(test.cfg)
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
		// Every answer is an entry the host list's grammar accepts.
		for _, host := range got {
			if _, err := egresslib.ParseHostEntry(host); err != nil {
				t.Errorf("%s: %q is not a host entry: %v", test.name, host, err)
			}
		}
	}
}
