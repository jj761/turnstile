-- KEYS: [1]=seq, [2]=did:<hash>, [3]=prequeue, [4]=state
-- ARGV: [1]=didHash, [2]=ttl_sec, [3]=opens_at_ms
local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local phase = redis.call('HGET', KEYS[4], 'prequeue_phase')
if phase == 'assigning' then
  return -2
end

local opens_at_ms = tonumber(ARGV[3])
if opens_at_ms > 0 and phase ~= 'done' then
  if now_ms < opens_at_ms then
    redis.call('SADD', KEYS[3], ARGV[1])
    return 0
  end
  return -2
end

local existing = redis.call('GET', KEYS[2])
if existing then
  return tonumber(existing)
end

local seq = redis.call('INCR', KEYS[1])
redis.call('SET', KEYS[2], seq, 'EX', tonumber(ARGV[2]))
return seq
