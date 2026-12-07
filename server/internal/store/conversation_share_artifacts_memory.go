package store

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

func (s *memoryStore) PutConversationShareArtifact(_ context.Context, shareID, ownerID string, artifact ConversationShareArtifact, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	share, ok := s.conversationShares[shareID]
	if !ok {
		return ErrConversationShareNotFound
	}
	if err := checkShareArtifactOwner(&share, ownerID, at); err != nil {
		return err
	}
	records := s.shareArtifacts[shareID]
	total := 0
	for _, a := range records {
		total += len(a.Data)
	}
	insert, err := checkShareArtifactAdmission(&share, artifact, records[artifact.ID].Descriptor, len(records), total)
	if !insert {
		return err
	}
	if records == nil {
		records = make(map[string]ConversationShareArtifact)
		s.shareArtifacts[shareID] = records
	}
	artifact.Descriptor = bytes.Clone(artifact.Descriptor)
	artifact.Data = bytes.Clone(artifact.Data)
	records[artifact.ID] = artifact
	return nil
}
func memoryShareArtifactDescriptors(records map[string]ConversationShareArtifact) []ConversationShareArtifact {
	list := make([]ConversationShareArtifact, 0, len(records))
	for _, a := range records {
		list = append(list, ConversationShareArtifact{ID: a.ID, Descriptor: bytes.Clone(a.Descriptor)})
	}
	return list
}
func (s *memoryStore) ListConversationShareArtifactDescriptors(_ context.Context, shareID string) ([]ConversationShareArtifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return memoryShareArtifactDescriptors(s.shareArtifacts[shareID]), nil
}
func (s *memoryStore) GetConversationShareArtifact(_ context.Context, shareID, id string) (*ConversationShareArtifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.shareArtifacts[shareID][id]
	if !ok {
		return nil, nil
	}
	a.Descriptor = bytes.Clone(a.Descriptor)
	a.Data = bytes.Clone(a.Data)
	return &a, nil
}
func validateMemoryConversationShareArtifacts(s *memoryStore, share ConversationShare, integrity json.RawMessage) error {
	return checkConversationShareArtifactDigest(share, memoryShareArtifactDescriptors(s.shareArtifacts[share.ID]), integrity)
}
