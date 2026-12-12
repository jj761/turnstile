-- KEYS: [1]=rl:<ipKey>
-- ARGV: [1]=interval_ms, [2]=burst_offset_ms
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local tat = tonumber(redis.call('GET', KEYS[1]) or '0')
if tat < now_ms then
  tat = now_ms
end

local interval_ms = tonumber(ARGV[1])
local burst_offset_ms = tonumber(ARGV[2])
local new_tat = tat + interval_ms

if new_tat - burst_offset_ms > now_ms then
  local retry_ms = (new_tat - burst_offset_ms) - now_ms
  return {0, retry_ms}
end

local ttl_ms = new_tat - now_ms
if ttl_ms < 1 then
  ttl_ms = 1
end
redis.call('SET', KEYS[1], new_tat, 'PX', ttl_ms)
return {1, 0}
