-- KEYS: [1]=leader, [2]=state, [3]=seq, [4]=checkpoints
-- ARGV: [1]=node|epoch, [2]=n
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return -1
end

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local seq_val = tonumber(redis.call('GET', KEYS[3]) or '0')
local cur_served = tonumber(redis.call('HGET', KEYS[2], 'served_upto') or '0')
local n = tonumber(ARGV[2])

local served = cur_served + n
if served > seq_val then
  served = seq_val
end
if served < cur_served then
  served = cur_served
end

redis.call('HSET', KEYS[2], 'served_upto', served, 'updated_ms', now_ms)
redis.call('LPUSH', KEYS[4], tostring(now_ms) .. ':' .. tostring(served))
redis.call('LTRIM', KEYS[4], 0, 599)
return served
