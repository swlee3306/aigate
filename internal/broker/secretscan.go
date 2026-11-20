package broker

import "aigate/internal/redact"

// LooksLikeSecret reports whether text has the shape of a credential: a
// private key header, an AWS access key id, a long quoted value assigned to
// api_key/secret/token/password, or a well-known token prefix. The broker
// refuses to send such text to the AI (second line after orchd's check).
// This is a best-effort second line of defence, not a guarantee: it matches
// well-known shapes only, and may flag harmless text; a match refuses the whole request with
// looks_like_secret (nothing is sent).
func LooksLikeSecret(text string) bool { return redact.LooksLikeSecret(text) }
