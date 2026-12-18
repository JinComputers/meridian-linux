package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"meridian/engine/params"
)

func KeyFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// ConfirmOrdinaryRouting checks the additive routing contract and returns a
// safe diagnostic reason when confirmation fails (without secrets or keys).
func ConfirmOrdinaryRouting(ctx context.Context, client *params.Client, key string) (bool, string) {
	switch r := client.Call(ctx, "/v1/params", map[string]string{"key": key, "routing_contract": "partner-v1", "transports": "udp,tcp,tls"}).(type) {
	case params.Ok:
		scope, _ := r.Body["routing_scope"].(string)
		if scope == "ordinary" {
			return true, "ordinary"
		}
		return false, fmt.Sprintf("unexpected routing_scope=%q", scope)
	case params.Refused:
		return false, fmt.Sprintf("refused code=%d err=%s", r.Code, r.Err)
	case params.Incompatible:
		return false, "incompatible"
	case params.Unavailable:
		return false, fmt.Sprintf("unavailable why=%s", r.Why)
	default:
		return false, "unknown params response"
	}
}

// OrdinaryRoutingConfirmed requires the additive routing contract. An old
// server which ignores the query cannot classify a new key as ordinary.
func OrdinaryRoutingConfirmed(ctx context.Context, client *params.Client, key string) bool {
	ok, _ := ConfirmOrdinaryRouting(ctx, client, key)
	return ok
}
