-- KEYS: [1]=leader
-- ARGV: [1]=node|epoch, [2]=ttl_ms
if redis.call('GET', KEYS[1]) == ARGV[1] then
  redis.call('PEXPIRE', KEYS[1], tonumber(ARGV[2]))
  return 1
end
return 0
