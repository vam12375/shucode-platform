package store

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

type conversationShareRequestKey struct{ ownerID, requestID string }

func cloneConversationShare(s ConversationShare) *ConversationShare {
	s.Rows = bytes.Clone(s.Rows)
	s.Integrity = bytes.Clone(s.Integrity)
	return &s
}

func (s *memoryStore) PrepareConversationShare(_ context.Context, input ConversationShare) (*ConversationShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := conversationShareRequestKey{input.OwnerID, input.RequestID}
	if existing, ok := s.conversationShareRequests[key]; ok {
		return cloneConversationShare(s.conversationShares[existing]), nil
	}
	if _, exists := s.conversationShares[input.ID]; exists {
		return nil, ErrConversationShareConflict
	}
	if _, exists := s.conversationShareCodes[input.Code]; exists {
		return nil, ErrConversationShareConflict
	}
	input.Rows, input.Integrity = nil, nil
	s.conversationShares[input.ID] = input
	s.conversationShareRequests[key] = input.ID
	s.conversationShareCodes[input.Code] = input.ID
	return cloneConversationShare(input), nil
}

func (s *memoryStore) GetConversationShare(_ context.Context, id string) (*ConversationShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	share, ok := s.conversationShares[id]
	if !ok {
		return nil, nil
	}
	return cloneConversationShare(share), nil
}

func (s *memoryStore) GetPublishedConversationShare(_ context.Context, code string) (*ConversationShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.conversationShareCodes[code]
	if !ok {
		return nil, nil
	}
	share := s.conversationShares[id]
	if share.Rows == nil {
		return nil, nil
	}
	return cloneConversationShare(share), nil
}

func (s *memoryStore) GetPublishedConversationShareMeta(_ context.Context, code string) (*ConversationShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.conversationShareCodes[code]
	if !ok {
		return nil, nil
	}
	share := s.conversationShares[id]
	if share.Rows == nil {
		return nil, nil
	}
	share.Rows = nil
	share.Integrity = nil
	return &share, nil
}

func (s *memoryStore) ConfirmConversationShare(_ context.Context, id, ownerID string, rows, integrity json.RawMessage, at time.Time) (*ConversationShare, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	share, ok := s.conversationShares[id]
	if !ok {
		return nil, ErrConversationShareNotFound
	}
	if err := canConfirmConversationShare(&share, ownerID, rows, integrity, at); err != nil {
		return nil, err
	}
	if share.Rows == nil {
		if err := validateMemoryConversationShareArtifacts(s, share, integrity); err != nil {
			return nil, err
		}
		share.Rows, share.Integrity = bytes.Clone(rows), bytes.Clone(integrity)
		s.conversationShares[id] = share
	}
	return cloneConversationShare(share), nil
}

func (s *memoryStore) DeleteExpiredConversationShares(_ context.Context, before time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var count int64
	for id, share := range s.conversationShares {
		if share.ExpiresAt.After(before) {
			continue
		}
		delete(s.conversationShareRequests, conversationShareRequestKey{share.OwnerID, share.RequestID})
		delete(s.conversationShareCodes, share.Code)
		delete(s.shareArtifacts, id)
		delete(s.conversationShares, id)
		count++
	}
	return count, nil
}
