// Package secrethosts binds a project secret to the hosts it may be sent to
// (issue 4105).
//
// A secret can carry a list of allowed hosts. A reference to such a secret
// resolves only when every destination that will receive the expanded value is
// on the list. The grammar of an entry is the one of the platform host lists
// (egresslib.ParseHostEntry): an exact host with an optional port, or
// "*.example.com" for the names under a domain (never the domain itself).
//
// The package is pure: it reads no vault and no setting. The vault layer
// (infra/centrysecrets) refuses a bound secret to a caller that names no
// destination, and the resolver (infra/storage) calls Check with the
// destinations of the expanded document.
package secrethosts

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"sort"
	"strings"

	"golang.org/x/net/idna"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib"
	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// MaxEntries bounds one list.
const MaxEntries = 32

// MaxEntryBytes bounds one entry: a 253-byte name, a colon and a port.
const MaxEntryBytes = 261

// NormalizeList validates a list an editor sent and returns it normalised:
// lower case, no trailing dot, internationalised names in their xn-- form,
// no duplicates, in the order given. An empty list is valid and means no
// binding.
func NormalizeList(raw []string) ([]string, error) {
	if len(raw) > MaxEntries {
		return nil, fmt.Errorf("a list holds at most %d hosts", MaxEntries)
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		entry, err := NormalizeEntry(item)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[entry]; dup {
			continue
		}
		seen[entry] = struct{}{}
		out = append(out, entry)
	}
	return out, nil
}

// NormalizeEntry validates and normalises one entry. It refuses a scheme, a
// path, user information, a bare "*", a CIDR block and a wildcard over a
// single label such as "*.com".
func NormalizeEntry(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxEntryBytes {
		return "", errors.New("a host is a name with an optional port, such as api.example.com or *.example.com:8443")
	}
	ascii, err := asciiEntry(trimmed)
	if err != nil {
		return "", err
	}
	entry, err := egresslib.ParseHostEntry(ascii)
	if err != nil {
		return "", errors.New("a host is a name with an optional port, such as api.example.com or *.example.com:8443; " +
			"a scheme, a path and a user name are not part of it")
	}
	text := entry.String()
	if entry.Kind() == egresslib.KindWildcard {
		host := text
		if h, _, splitErr := net.SplitHostPort(text); splitErr == nil {
			host = h
		}
		if !strings.Contains(strings.TrimPrefix(host, "*."), ".") {
			return "", errors.New("a wildcard needs a domain of at least two labels, such as *.example.com")
		}
	}
	return text, nil
}

// asciiEntry converts the host part of an entry with non-ASCII characters to
// its xn-- form and leaves an ASCII entry as it is.
func asciiEntry(entry string) (string, error) {
	ascii := true
	for i := 0; i < len(entry); i++ {
		if entry[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return entry, nil
	}
	prefix, rest, port := "", entry, ""
	if strings.HasPrefix(rest, "*.") {
		prefix, rest = "*.", rest[2:]
	}
	if strings.Count(rest, ":") == 1 {
		i := strings.LastIndex(rest, ":")
		rest, port = rest[:i], rest[i:]
	}
	converted, err := idna.Lookup.ToASCII(rest)
	if err != nil {
		return "", errors.New("the host name is not a valid internationalised name")
	}
	return prefix + converted + port, nil
}

// canonicalURL reduces a destination to scheme://host[:port] with an ASCII,
// lower-case host, or "" when it names no usable destination. A URL with user
// information, or with a scheme other than http, https, ws, wss and tcp, names
// none: the value would travel to a host the check cannot read.
func canonicalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss", "tcp":
	default:
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return ""
	}
	if net.ParseIP(host) == nil {
		converted, convErr := idna.Lookup.ToASCII(host)
		if convErr != nil {
			return ""
		}
		host = converted
	}
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		authority += ":" + port
	}
	return strings.ToLower(u.Scheme) + "://" + authority
}

// Allows reports whether the destination is on the list. It fails closed: an
// empty list, a list that does not parse and a destination that cannot be read
// all answer false.
func Allows(list []string, destination string) bool {
	if len(list) == 0 {
		return false
	}
	canonical := canonicalURL(destination)
	if canonical == "" {
		return false
	}
	allowlist, err := egresslib.Parse(list)
	if err != nil || !allowlist.Configured() {
		return false
	}
	return allowlist.Allows(canonical)
}

// HostOf names the host of a destination for a message, "" when it has none.
func HostOf(destination string) string {
	if u, err := url.Parse(strings.TrimSpace(destination)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return ""
}

// Kind says why a reference was refused.
type Kind string

const (
	// KindNotListed: a destination is not on the secret's list.
	KindNotListed Kind = "host_not_allowed"
	// KindNoDestination: the place that would use the value names no
	// destination, so the list cannot be checked.
	KindNoDestination Kind = "destination_unknown"
	// KindListRequired: the deployment requires a list and the secret has none.
	KindListRequired Kind = "hosts_missing"
	// KindUnreadable: the list or the setting could not be read.
	KindUnreadable Kind = "hosts_unreadable"
)

// Refusal is the error of a reference that may not resolve. It names the
// secret and the host, never a value.
type Refusal struct {
	Secret string
	// Host is the refused host, "" when the address is not plain text in the
	// stored settings (see NamePlainHostOnly).
	Host string
	Kind Kind
	// Type is the toolkit or credential type that names no host, for
	// KindNoDestination.
	Type string
}

// Code is the registered fault code of the refusal (libs/go/faults).
func (e *Refusal) Code() faults.Code {
	switch e.Kind {
	case KindNotListed:
		return faults.SecretHostNotAllowed
	case KindNoDestination:
		return faults.SecretDestinationUnknown
	case KindListRequired:
		return faults.SecretHostsRequired
	default:
		return faults.SecretHostsUnreadable
	}
}

func (e *Refusal) Error() string {
	switch e.Kind {
	case KindNotListed:
		if e.Host == "" {
			return fmt.Sprintf("The secret %q is limited to other hosts, and the address it would be sent to is not one of them.", e.Secret)
		}
		return fmt.Sprintf("The secret %q is limited to other hosts. It cannot be sent to %s.", e.Secret, e.Host)
	case KindNoDestination:
		if e.Type != "" {
			return fmt.Sprintf("The secret %q has a list of allowed hosts, but the type %q names no host, so a secret with a host list cannot be used here.", e.Secret, e.Type)
		}
		return fmt.Sprintf("The secret %q is limited to listed hosts. This place does not name a host, so the secret cannot be used here.", e.Secret)
	case KindListRequired:
		return fmt.Sprintf("The secret %q has no list of allowed hosts, and this deployment requires one.", e.Secret)
	default:
		return fmt.Sprintf("The list of allowed hosts of the secret %q could not be read, so the secret was not used.", e.Secret)
	}
}

// Check answers nil when every destination is on the list. With no destination
// it refuses: a bound secret is never used where nothing says where it goes.
func Check(secret string, list, destinations []string) error {
	if len(destinations) == 0 {
		return &Refusal{Secret: secret, Kind: KindNoDestination}
	}
	for _, destination := range destinations {
		if strings.HasPrefix(destination, "*.") {
			if !Covered(list, destination) {
				return &Refusal{Secret: secret, Host: destination, Kind: KindNotListed}
			}
			continue
		}
		if !Allows(list, destination) {
			return &Refusal{Secret: secret, Host: HostOf(destination), Kind: KindNotListed}
		}
	}
	return nil
}

// LogRefusal writes the structured line of a refusal (fault code, secret, host,
// never a value) when err is one, and reports whether it was. It is for the
// places whose caller can show only a fixed policy answer: an operator reads
// the line and finds which secret and which host.
func LogRefusal(ctx context.Context, place string, err error) bool {
	refusal, ok := AsRefusal(err)
	if !ok {
		return false
	}
	slog.WarnContext(ctx, "a secret was refused for its destination",
		"place", place, "code", string(refusal.Code()), "secret", refusal.Secret, "host", refusal.Host)
	return true
}

// AsRefusal finds a refusal in err. Its text names the secret and the host and
// never a value, so a caller that has only a fixed policy answer adds it to
// that answer for the person who runs or tests the toolkit.
func AsRefusal(err error) (*Refusal, bool) {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return refusal, true
	}
	return nil, false
}

// Requirement reads the administrator setting "a project secret needs a list of
// allowed hosts".
type Requirement func(ctx context.Context) (bool, error)

// RequireList is the one rule of that setting, for every reader that sends a
// value to a host. A secret with a list passes. A secret without one is refused
// when the setting is on, and so is any secret when the setting cannot be read.
// A nil requirement means the reader has no setting to read: it passes.
func RequireList(ctx context.Context, requirement Requirement, secret string, list []string) error {
	if len(list) > 0 || requirement == nil {
		return nil
	}
	required, err := requirement(ctx)
	if err != nil {
		return &Refusal{Secret: secret, Kind: KindUnreadable}
	}
	if required {
		return &Refusal{Secret: secret, Kind: KindListRequired}
	}
	return nil
}

// urlKeySuffixes mark a settings key that holds an address.
var urlKeySuffixes = []string{"url", "uri", "endpoint", "host", "hostname", "server", "domain"}

// skippedKeys hold request headers or environment values, never an address the
// document is sent to.
var skippedKeys = map[string]struct{}{"headers": {}, "env": {}}

// DestinationsIn returns the addresses a settings document points at, in a
// fixed order and without duplicates: every string value that is a URL with a
// scheme, and the value of every key that names an address (url, base_url,
// endpoint, host and similar). Text that holds spaces is not an address.
func DestinationsIn(doc any) []string {
	seen := map[string]struct{}{}
	var out []string
	collectDestinations(doc, "", seen, &out, 0)
	return out
}

func collectDestinations(value any, key string, seen map[string]struct{}, out *[]string, depth int) {
	if depth > 32 {
		return
	}
	switch typed := value.(type) {
	case map[string]any:
		names := make([]string, 0, len(typed))
		for name := range typed {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if _, skip := skippedKeys[strings.ToLower(name)]; skip {
				continue
			}
			collectDestinations(typed[name], name, seen, out, depth+1)
		}
	case []any:
		for _, item := range typed {
			collectDestinations(item, key, seen, out, depth+1)
		}
	case string:
		if address, ok := addressOf(typed, key); ok {
			if _, dup := seen[address]; !dup {
				seen[address] = struct{}{}
				*out = append(*out, address)
			}
		}
	}
}

func addressOf(value, key string) (string, bool) {
	text := strings.TrimSpace(value)
	if text == "" || text == "-" || len(text) > 2048 || strings.ContainsAny(text, " \t\r\n") || strings.Contains(text, "{{secret.") {
		return "", false
	}
	lower := strings.ToLower(text)
	for _, scheme := range []string{"http://", "https://", "ws://", "wss://"} {
		if strings.HasPrefix(lower, scheme) {
			return text, true
		}
	}
	name := strings.ToLower(key)
	for _, suffix := range urlKeySuffixes {
		if strings.HasSuffix(name, suffix) {
			if strings.Contains(text, "://") {
				return text, true
			}
			return "https://" + text, true
		}
	}
	return "", false
}

type ctxKey struct{}

// WithDestinations returns a context that carries destinations the resolver
// adds to the ones it finds in the expanded document: the address of the
// settings that hold a secret in a sibling field (headers), of the toolkit
// that a nested credential belongs to, or of a database host.
func WithDestinations(ctx context.Context, destinations ...string) context.Context {
	if len(destinations) == 0 {
		return ctx
	}
	merged := append(append([]string{}, DestinationsFrom(ctx)...), destinations...)
	return context.WithValue(ctx, ctxKey{}, merged)
}

type fieldCtxKey struct{}

// WithFieldDestinations says where the value of one settings field goes, when
// that is not where the rest of the document goes (an OAuth client secret goes
// to the token endpoint and nowhere else). A secret that is referenced only in
// that field is checked against these destinations alone; a secret referenced
// elsewhere too is checked against both.
func WithFieldDestinations(ctx context.Context, field string, destinations ...string) context.Context {
	if len(destinations) == 0 {
		return ctx
	}
	merged := map[string][]string{}
	for key, list := range FieldDestinationsFrom(ctx) {
		merged[key] = list
	}
	merged[field] = append(append([]string{}, merged[field]...), destinations...)
	return context.WithValue(ctx, fieldCtxKey{}, merged)
}

// FieldDestinationsFrom returns what WithFieldDestinations stored.
func FieldDestinationsFrom(ctx context.Context) map[string][]string {
	if ctx == nil {
		return nil
	}
	fields, _ := ctx.Value(fieldCtxKey{}).(map[string][]string)
	return fields
}

// DestinationsFrom returns what WithDestinations stored.
func DestinationsFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	list, _ := ctx.Value(ctxKey{}).([]string)
	return list
}

// Merge joins the declared destinations with the ones the scan found. A
// scanned address whose host is already declared adds nothing: the declaration
// is the more exact (it can carry a port the bare address does not).
func Merge(declared, scanned []string) []string {
	out := append([]string{}, declared...)
	hosts := map[string]struct{}{}
	for _, d := range declared {
		hosts[strings.ToLower(HostOf(d))] = struct{}{}
	}
	for _, s := range scanned {
		if _, known := hosts[strings.ToLower(HostOf(s))]; known && HostOf(s) != "" {
			continue
		}
		out = append(out, s)
	}
	return out
}
