-- KEYS: [1]=leader, [2]=state
-- ARGV: [1]=node|epoch, [2]=phase
if redis.call('GET', KEYS[1]) ~= ARGV[1] then
  return 0
end
redis.call('HSET', KEYS[2], 'prequeue_phase', ARGV[2])
return 1
