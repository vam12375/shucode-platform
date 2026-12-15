package store

import (
	"context"
	"sort"
	"time"
)

func (s *memoryStore) CreateAPIKey(_ context.Context, record APIKeyRecord) error {
	if !validNewAPIKey(record) {
		return ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	owner, ok := s.users[record.UserID]
	wallet := s.teams[record.BillingAccountID]
	if !ok || owner.DisabledAt != nil || s.personalAccounts[record.UserID] != record.BillingAccountID ||
		wallet.ID == "" || wallet.DisabledAt != nil {
		return ErrPersonalAccountForbidden
	}
	if _, exists := s.apiKeys[record.ID]; exists {
		return ErrInvalidInput
	}
	for _, key := range s.apiKeys {
		if key.TokenHash == record.TokenHash {
			return ErrInvalidInput
		}
	}
	s.apiKeys[record.ID] = cloneAPIKey(record)
	return nil
}

func (s *memoryStore) FindAPIKeyByHash(_ context.Context, hash string) (*APIKeyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range s.apiKeys {
		if key.TokenHash == hash {
			copy := cloneAPIKey(key)
			return &copy, nil
		}
	}
	return nil, nil
}

func (s *memoryStore) FindAPIKeyForUser(_ context.Context, userID, keyID string) (*APIKeyRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.apiKeys[keyID]
	if !ok || key.UserID != userID {
		return nil, nil
	}
	key = cloneAPIKey(key)
	key.TokenHash = ""
	return &key, nil
}

func (s *memoryStore) ListAPIKeys(_ context.Context, userID string) ([]APIKeyUsage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	totals := map[string]APIKeyUsage{}
	for _, record := range s.usage {
		if record.UserID == userID && record.APIKeyID != "" {
			total := totals[record.APIKeyID]
			total.Requests++
			total.CreditsMicro += record.CreditsMicro
			totals[record.APIKeyID] = total
		}
	}
	out := []APIKeyUsage{}
	for _, key := range s.apiKeys {
		if key.UserID != userID {
			continue
		}
		total := totals[key.ID]
		total.APIKeyRecord = cloneAPIKey(key)
		total.TokenHash = ""
		out = append(out, total)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func (s *memoryStore) RevokeAPIKey(_ context.Context, userID, keyID string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.apiKeys[keyID]
	if !ok || key.UserID != userID {
		return false, nil
	}
	if key.RevokedAt == nil {
		key.RevokedAt = &at
		s.apiKeys[keyID] = key
	}
	return true, nil
}

func (s *memoryStore) revokeAPIKeysForUserLocked(userID string, at time.Time) {
	for id, key := range s.apiKeys {
		if key.UserID == userID && key.RevokedAt == nil {
			key.RevokedAt = &at
			s.apiKeys[id] = key
		}
	}
}

func (s *memoryStore) UpdateAPIKeyLimits(_ context.Context, userID, keyID string, limits APIKeyLimits) (bool, error) {
	if !validAPIKeyLimits(limits) {
		return false, ErrInvalidInput
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key, ok := s.apiKeys[keyID]
	if !ok || key.UserID != userID || key.RevokedAt != nil {
		return false, nil
	}
	key.APIKeyLimits = cloneAPIKeyLimits(limits)
	s.apiKeys[keyID] = key
	return true, nil
}

func (s *memoryStore) SumAPIKeyUsage(_ context.Context, keyID string, now time.Time) (APIKeyUsageTotals, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sumAPIKeyUsageLocked(keyID, now, time.Time{}), nil
}

func (s *memoryStore) sumAPIKeyUsageLocked(keyID string, now, from time.Time) APIKeyUsageTotals {
	var out APIKeyUsageTotals
	start5h, start1d, start7d := now.Add(-5*time.Hour), now.Add(-24*time.Hour), now.Add(-7*24*time.Hour)
	for i := range s.usage {
		record := &s.usage[i]
		if record.APIKeyID != keyID || (!from.IsZero() && record.CreatedAt.Before(from)) {
			continue
		}
		out.TotalMicro += record.CreditsMicro
		if !record.CreatedAt.Before(start5h) {
			out.Window5hMicro += record.CreditsMicro
		}
		if !record.CreatedAt.Before(start1d) {
			out.Window1dMicro += record.CreditsMicro
		}
		if !record.CreatedAt.Before(start7d) {
			out.Window7dMicro += record.CreditsMicro
		}
	}
	return out
}

// apiKeyLimitDecisionLocked 与 Postgres 的 apiKeyLimitDecision 同口径，调用方持有 s.mu。
func (s *memoryStore) apiKeyLimitDecisionLocked(key APIKeyRecord, now time.Time) ReserveResult {
	from, check := key.admissionUsageFrom(now)
	if !check {
		return ReserveReserved
	}
	t := s.sumAPIKeyUsageLocked(key.ID, now, from)
	return apiKeyLimitVerdict(&key, t.TotalMicro, t.Window5hMicro, t.Window1dMicro, t.Window7dMicro)
}

func cloneAPIKey(key APIKeyRecord) APIKeyRecord {
	key.APIKeyLimits = cloneAPIKeyLimits(key.APIKeyLimits)
	key.ExpiresAt = copyTime(key.ExpiresAt)
	key.RevokedAt = copyTime(key.RevokedAt)
	key.LastUsedAt = copyTime(key.LastUsedAt)
	return key
}
