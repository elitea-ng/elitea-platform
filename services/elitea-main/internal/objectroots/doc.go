// Package objectroots holds what the roots of the project keys have in
// common (ADR-0063, decision 3): the two ways a root can fail, a bounded retry,
// a guarded HTTP client that talks to one named host, and the metrics. The
// providers are in the packages below it: transit, awskms, gcpkms and azurekv.
// The vault key ring is the default root and is in internal/objectkeys.
//
// # Two failures
//
//   - ErrUnreachable: the root did not answer, or answered that it is busy
//     (timeout, connection error, 5xx, throttling). The call is repeated a few
//     times, then the caller gets this error. Keys that are in memory go on
//     until their time in the cache ends; nothing is kept longer.
//   - ErrRefused: the root answered, and the answer is no (credentials not
//     accepted, key disabled or gone, the wrapped key does not open for this
//     project or version, a configuration the root cannot work with). It is not
//     repeated: another try gives the same answer. ErrMisconfigured is a
//     refusal that comes from our own side of the configuration.
//
// # What every provider does
//
//   - The project and the key version are bound to the wrapped key by the means
//     of the provider (context, encryption context, additional authenticated
//     data), or, where the provider has none (an RSA key), by a digest of the
//     binding inside the wrapped bytes, which catches a wrapped key that was
//     moved to another project or version.
//   - Credentials come from the workload identity of the platform (Kubernetes
//     service account, GKE Workload Identity, EKS IRSA or Pod Identity, AKS
//     Workload Identity). A static key is refused.
//   - Every request to the root goes through the egress guard of elitea-main
//     (internal/infra/egress), to one host only: the host that the
//     configuration names. The guard refuses private addresses unless the
//     operator names them in ELITEA_OBJECT_ENCRYPTION_EGRESS_ALLOWLIST (a
//     private endpoint of a cloud, an OpenBao in the cluster); link-local and
//     metadata addresses are refused always. No HTTP proxy is used. A redirect
//     is never followed.
//   - Errors carry a fixed reason and, for a cloud, the name of the error that
//     the cloud documents. Never the text of the answer, never a key, never a
//     wrapped key.
package objectroots
