-- KEYS: [1]=redeemed:<seq>, [2]=redeems
-- ARGV: [1]=sid, [2]=ttl_sec
local ok = redis.call('SET', KEYS[1], ARGV[1], 'NX', 'EX', tonumber(ARGV[2]))
if ok then
  redis.call('INCR', KEYS[2])
  return 1
end

local cur = redis.call('GET', KEYS[1])
if cur == ARGV[1] then
  return 1
end
return 0
