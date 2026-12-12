-- KEYS: [1]=leader, [2]=state
-- ARGV: [1]=node|epoch, [2]=room_active, [3]=admit_rate, [4]=tickets_per_sec, [5]=redeem_ratio, [6]=join_rate
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return 0
end

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

redis.call('HSET', KEYS[2],
  'room_active', ARGV[2],
  'admit_rate', ARGV[3],
  'tickets_per_sec', ARGV[4],
  'redeem_ratio', ARGV[5],
  'join_rate', ARGV[6],
  'updated_ms', now_ms)
return 1
