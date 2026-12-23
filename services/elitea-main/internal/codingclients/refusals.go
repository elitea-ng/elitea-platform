package codingclients

import "github.com/elitea-ng/elitea-platform/libs/go/faults"

// RegistrationRefusals are the registered codes of the refusals of the client
// registration endpoint (ADR-0064 Amendment 2, A2.7 and A2.11). The endpoint
// itself is built by #4277; the codes and the dynamic_registration setting they
// belong to are registered here so that it raises codes that already exist and
// that the guide already documents.
var RegistrationRefusals = []faults.Code{
	faults.NativeAuthRegistrationDisabled,
	faults.NativeAuthRegistrationRateLimited,
	faults.NativeAuthRegistrationInvalid,
}
