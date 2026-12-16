package workloadidentity

import (
	"regexp"
	"strings"
)

// validate.go — the formats of the keyless credential fields (issue #3887).
//
// Every one of these values goes into a URL the gateway builds (the regional
// STS host, the Entra tenant path, the IAM Credentials path) or into a signed
// request. A loose check here is a host or path injection, so each is a
// strict pattern. elitea-main applies the same patterns on save
// (internal/api/v2/configurations/keyless_credentials.go); the gateway checks
// again because the row is read from the database, not from that handler.

var (
	// aws (commercial) and aws-us-gov. The China partition uses another STS
	// domain and is not served.
	awsRoleARNPattern     = regexp.MustCompile(`^arn:aws(-us-gov)?:iam::\d{12}:role/[\w+=,.@/-]{1,512}$`)
	awsRegionPattern      = regexp.MustCompile(`^[a-z]{2}(-gov)?-[a-z]+-\d{1,2}$`)
	awsSessionNamePattern = regexp.MustCompile(`^[\w+=,.@-]{2,64}$`)
	guidPattern           = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	googleSAPattern       = regexp.MustCompile(`^[a-z0-9-]{1,63}@[a-z0-9-]{1,63}\.iam\.gserviceaccount\.com$`)
	wifProviderPattern    = regexp.MustCompile(
		`^projects/\d{1,20}/locations/global/workloadIdentityPools/[a-z0-9-]{4,32}/providers/[a-z0-9-]{4,32}$`)
)

// ValidAWSRoleARN reports whether v is an IAM role ARN of a served partition.
func ValidAWSRoleARN(v string) bool { return awsRoleARNPattern.MatchString(v) }

// ValidAWSRegion reports whether v is an AWS region name the regional STS
// host can be built from (cn-* is refused: another domain).
func ValidAWSRegion(v string) bool {
	return awsRegionPattern.MatchString(v) && !strings.HasPrefix(v, "cn-")
}

// ValidAWSSessionName reports whether v is a valid STS role session name.
func ValidAWSSessionName(v string) bool { return awsSessionNamePattern.MatchString(v) }

// ValidGUID reports whether v is a GUID (an Entra tenant or client id).
func ValidGUID(v string) bool { return guidPattern.MatchString(v) }

// ValidGoogleServiceAccount reports whether v is a user-managed Google
// service-account email.
func ValidGoogleServiceAccount(v string) bool { return googleSAPattern.MatchString(v) }

// NormalizeWIFProvider returns the Workload Identity Federation provider
// resource name without the `//iam.googleapis.com/` prefix, and false when it
// is not one.
func NormalizeWIFProvider(v string) (string, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "//iam.googleapis.com/")
	return v, wifProviderPattern.MatchString(v)
}
