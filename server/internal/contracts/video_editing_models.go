package contracts

// VideoEditingModel 只公开后期 Agent 可选择的档位。空数组表示使用模型默认设置。
type VideoEditingModel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	VideoEditingCapability
}

type VideoEditingCapability struct {
	Available         bool     `json:"available"`
	ReasoningLevels   []string `json:"reasoningLevels"`
	UnavailableReason string   `json:"unavailableReason,omitempty"`
}

type VideoEditingModelCatalog struct {
	Models         []VideoEditingModel `json:"models"`
	DefaultModelID string              `json:"defaultModelId,omitempty"`
}
