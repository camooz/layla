-- Atomic token-bucket update.
--
-- KEYS[1] bucket key
-- ARGV[1] refill rate in tokens per second
-- ARGV[2] burst capacity
-- ARGV[3] token cost
-- ARGV[4] key TTL in milliseconds
--
-- Returns: {allowed, remaining, retry_after_ms, reset_after_ms, burst}

local key = KEYS[1]
local rate = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])
local ttl_ms = tonumber(ARGV[4])

-- Redis TIME is the clock authority so horizontally scaled app nodes do not
-- drift relative to each other.
local now = redis.call('TIME')
local now_ms = tonumber(now[1]) * 1000 + math.floor(tonumber(now[2]) / 1000)

local values = redis.call('HMGET', key, 'tokens', 'last_refill')
local tokens = tonumber(values[1])
local last_refill = tonumber(values[2])

if tokens == nil then
  tokens = burst
  last_refill = now_ms
end

local elapsed_ms = now_ms - last_refill
if elapsed_ms < 0 then
  elapsed_ms = 0
end

tokens = math.min(burst, tokens + (elapsed_ms * rate / 1000.0))

local allowed = 0
local retry_after_ms = 0
if tokens >= cost then
  tokens = tokens - cost
  allowed = 1
else
  retry_after_ms = math.ceil((cost - tokens) / rate * 1000.0)
end

redis.call('HSET', key, 'tokens', tokens, 'last_refill', now_ms)
redis.call('PEXPIRE', key, ttl_ms)

local reset_after_ms = 0
if tokens < burst then
  reset_after_ms = math.ceil((burst - tokens) / rate * 1000.0)
end

return {allowed, math.floor(tokens), retry_after_ms, reset_after_ms, burst}
