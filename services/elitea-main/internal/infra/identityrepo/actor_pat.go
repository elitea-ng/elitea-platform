package identityrepo

// ActorPATName is the `auth_core__token.name` that earlier releases wrote
// when they issued a legacy-format personal access token on a person's
// behalf at first sign-in.
//
// Since issue 2961 no release writes it. The runtime mints a short-lived v2
// token of purpose `run` for each run instead (authsvc.PurposeTokenMinter),
// so a sign-in creates no credential. Rows with this name that an earlier
// release wrote stay valid until their owner deletes them; the
// legacy_format_tokens posture check lists them with the other legacy
// tokens. The name is kept so that check and the operator documentation
// can name them.
const ActorPATName = "Auto-issued at first sign-in (revocable)"
