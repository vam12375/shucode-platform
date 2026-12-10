package apiapp

import (
	"context"
	"testing"

	"github.com/vam12375/shucode-platform/server/internal/store"
)

type legacyMixedUserConfigStore struct {
	store.PlatformStore
	modelID string
	route   store.ModelProtocolBinding
}

func (s legacyMixedUserConfigStore) ModelProtocolBindings(ctx context.Context, modelIDs []string) (map[string][]store.ModelProtocolBinding, error) {
	bindings, err := s.PlatformStore.ModelProtocolBindings(ctx, modelIDs)
	if err != nil {
		return nil, err
	}
	if _, present := bindings[s.modelID]; present {
		bindings[s.modelID] = append(bindings[s.modelID], s.route)
	}
	return bindings, nil
}

func TestUserConfigRejectsMixedPoolBeforeFilteringUndecryptableProvider(t *testing.T) {
	f, token, teamID := newUserConfigPolicyFixture(t)
	ctx := context.Background()
	if _, err := f.store.SaveTeamPolicy(ctx, store.TeamPolicyRecord{TeamID: teamID, AllowedModelIDs: []string{"model-a"}}); err != nil {
		t.Fatal(err)
	}
	createProvider := func(name string, protocol store.UpstreamProtocol) *store.UpstreamProviderRecord {
		t.Helper()
		provider, err := f.store.CreateUpstreamProvider(ctx, store.CreateUpstreamProviderInput{
			Name: name, BaseURL: f.upstream.URL, Protocol: protocol, Enabled: boolPointer(true),
		})
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	chatProvider := createProvider("chat-provider", store.ProtocolOpenAIChatCompletions)
	responsesProvider := createProvider("responses-provider", store.ProtocolOpenAIResponses)
	if _, err := f.store.CreateUpstreamRoute(ctx, store.CreateUpstreamRouteInput{
		ModelID: "model-a", ProviderID: chatProvider.ID, Priority: 1, Weight: 1, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	f.deps.Store = legacyMixedUserConfigStore{
		PlatformStore: f.store,
		modelID:       "model-a",
		route: store.ModelProtocolBinding{
			ProviderID: responsesProvider.ID, Protocol: responsesProvider.Protocol,
			RouteEnabled: true, ProviderEnabled: true, APIKeyCiphertext: "invalid-ciphertext",
		},
	}

	response := requestUserConfig(f, token, "")
	if response.Code != 200 {
		t.Fatalf("user-config: %d %s", response.Code, response.Body.String())
	}
	personal := dataOf(t, response)["envelope"].(map[string]any)["personalConfig"].(map[string]any)
	provider := personal["providerConfigRules"].(map[string]any)["providerRules"].([]any)[0].(map[string]any)
	modelIDs := provider["config"].(map[string]any)["personalModelIds"].([]any)
	if len(modelIDs) != 0 {
		t.Fatalf("damaged credentials must not hide a mixed protocol pool: %+v", modelIDs)
	}
}
