package store

import "hash/fnv"

const usageRollupShardCount = 32

// 每个账务事务只碰一个桶，消除批量 UPSERT 对多个分片的反序加锁。
// 请求号可由不同团队复用，优先按实际入账记录的唯一 ID 分散写入。
func usageRollupShardID(record UsageRecord) int16 {
	h := fnv.New32a()
	key := record.ID
	if key == "" {
		key = record.RequestID
	}
	_, _ = h.Write([]byte(key))
	return int16(h.Sum32() % usageRollupShardCount)
}
