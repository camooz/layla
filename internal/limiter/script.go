package limiter

import _ "embed"

// TokenBucketScript is the Redis Lua implementation of the token bucket.
// It is loaded by the Redis store and executed with EVALSHA.
//
//go:embed scripts/token_bucket.lua
var TokenBucketScript string
