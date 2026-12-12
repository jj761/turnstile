-- KEYS: [1]=leader, [2]=epoch
-- ARGV: [1]=node, [2]=ttl_ms
local cur = redis.call('GET', KEYS[1])
if cur then
  return cur
end

local e = redis.call('INCR', KEYS[2])
local val = ARGV[1] .. '|' .. tostring(e)
redis.call('SET', KEYS[1], val, 'PX', tonumber(ARGV[2]))
return val
