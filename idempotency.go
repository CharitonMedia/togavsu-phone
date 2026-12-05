package phone

import (
	"context"
	"crypto/sha256"
	"fmt"
)

type requestIDKey struct{}

func withRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}
func stableID(key string) string {
	sum := sha256.Sum256([]byte(key))
	sum[uuidSecond] = (sum[uuidSecond] & uuidVersionMask) | uuidVersion
	sum[uuidThird] = (sum[uuidThird] & uuidVariantMask) | uuidVariant
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[:uuidFirst], sum[uuidFirst:uuidSecond], sum[uuidSecond:uuidThird], sum[uuidThird:uuidFourth], sum[uuidFourth:uuidEnd])
}
