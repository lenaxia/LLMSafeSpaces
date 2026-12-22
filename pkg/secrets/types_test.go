package secrets

import (
	"encoding/json"
	"testing"
)

func TestLLMProviderData_MarshalUnmarshal(t *testing.T) {
	src := LLMProviderData{
		Kind:       "anthropic",
		Slug:       "anthropic",
		APIKey:     "sk-ant-api03-secret",
		BaseURL:    "https://api.anthropic.com/v1",
		Default:    "anthropic/claude-sonnet-4-5-20250929",
		SmallModel: "anthropic/claude-haiku-4-5-20250929",
		Models: []LLMModelConfig{
			{ID: "claude-sonnet-4-5-20250929", Label: "Claude Sonnet 4.5"},
			{ID: "claude-haiku-4-5-20250929"},
		},
	}

	data, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	var dst LLMProviderData
	if err := json.Unmarshal(data, &dst); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if dst.Kind != src.Kind {
		t.Errorf("Kind: got %q, want %q", dst.Kind, src.Kind)
	}
	if dst.Slug != src.Slug {
		t.Errorf("Slug: got %q, want %q", dst.Slug, src.Slug)
	}
	if dst.APIKey != src.APIKey {
		t.Errorf("APIKey: got %q, want %q", dst.APIKey, src.APIKey)
	}
	if dst.BaseURL != src.BaseURL {
		t.Errorf("BaseURL: got %q, want %q", dst.BaseURL, src.BaseURL)
	}
	if dst.Default != src.Default {
		t.Errorf("Default: got %q, want %q", dst.Default, src.Default)
	}
	if dst.SmallModel != src.SmallModel {
		t.Errorf("SmallModel: got %q, want %q", dst.SmallModel, src.SmallModel)
	}
	if len(dst.Models) != 2 {
		t.Fatalf("Models: got %d, want 2", len(dst.Models))
	}
	if dst.Models[0].ID != "claude-sonnet-4-5-20250929" {
		t.Errorf("Models[0].ID: got %q", dst.Models[0].ID)
	}
	if dst.Models[0].Label != "Claude Sonnet 4.5" {
		t.Errorf("Models[0].Label: got %q", dst.Models[0].Label)
	}
}

func TestLLMProviderData_MarshalUnmarshal_Minimal(t *testing.T) {
	src := LLMProviderData{
		Kind:   "openai",
		Slug:   "openai",
		APIKey: "sk-openai-key",
	}

	data, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	var dst LLMProviderData
	if err := json.Unmarshal(data, &dst); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}

	if dst.Kind != "openai" {
		t.Errorf("Kind: got %q, want openai", dst.Kind)
	}
	if dst.Slug != "openai" {
		t.Errorf("Slug: got %q, want openai", dst.Slug)
	}
	if dst.APIKey != "sk-openai-key" {
		t.Errorf("APIKey: got %q", dst.APIKey)
	}
	if dst.BaseURL != "" {
		t.Errorf("BaseURL should be empty for minimal input, got %q", dst.BaseURL)
	}
	if dst.Default != "" {
		t.Errorf("Default should be empty for minimal input, got %q", dst.Default)
	}
	if len(dst.Models) != 0 {
		t.Errorf("Models should be empty for minimal input, got %d", len(dst.Models))
	}
}

func TestLLMProviderData_Unmarshal_InvalidJSON(t *testing.T) {
	var dst LLMProviderData
	err := json.Unmarshal([]byte(`not json`), &dst)
	if err == nil {
		t.Fatal("Expected error for invalid JSON")
	}
}

func TestLLMProviderData_Unmarshal_ExtraFields(t *testing.T) {
	raw := `{"kind":"anthropic","slug":"anthropic","apiKey":"sk-...","unknown_field":"value"}`
	var dst LLMProviderData
	if err := json.Unmarshal([]byte(raw), &dst); err != nil {
		t.Fatalf("Unmarshal with extra fields should succeed: %v", err)
	}
	if dst.Slug != "anthropic" {
		t.Errorf("Slug: got %q", dst.Slug)
	}
}

func TestLLMProviderData_Models_OmitEmpty(t *testing.T) {
	src := LLMProviderData{
		Kind:   "anthropic",
		Slug:   "anthropic",
		APIKey: "sk-...",
	}

	data, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}

	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal to map failed: %v", err)
	}

	if _, ok := raw["models"]; ok {
		t.Error("models key should be omitted when empty (omitempty)")
	}
}

func TestSecretTypeLLMProvider_Valid(t *testing.T) {
	if !ValidSecretTypes[SecretTypeLLMProvider] {
		t.Error("SecretTypeLLMProvider should be in ValidSecretTypes")
	}
}

func TestSecretTypeLLMProvider_InTypeList(t *testing.T) {
	types := ValidSecretTypesList()
	found := false
	for _, st := range types {
		if st == SecretTypeLLMProvider {
			found = true
			break
		}
	}
	if !found {
		t.Error("SecretTypeLLMProvider should appear in ValidSecretTypesList")
	}
}

func TestLLMProvider_MetadataRequirements(t *testing.T) {
	reqs, ok := MetadataRequirementsBySecretType[SecretTypeLLMProvider]
	if !ok {
		t.Fatal("MetadataRequirementsBySecretType should have entry for llm-provider")
	}
	// llm-provider stores all config in the value JSON; metadata is optional,
	// so the requirements list is empty.
	if len(reqs) != 0 {
		t.Errorf("llm-provider should have no required metadata keys, got %v", reqs)
	}
}

// TestLLMProviderData_Validate_IRSABacked pins the IRSA-backed branch of
// Validate() (bedrock-irsa-design-sketch.md §2/§3): no stored APIKey
// (the pod's own AWS identity is the credential), Region required.
func TestLLMProviderData_Validate_IRSABacked(t *testing.T) {
	t.Run("valid IRSA-backed credential", func(t *testing.T) {
		pd := LLMProviderData{Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2"}
		if err := pd.Validate(); err != nil {
			t.Errorf("expected valid IRSA-backed credential to pass Validate(), got: %v", err)
		}
	})

	t.Run("rejects a stored APIKey on an IRSA-backed credential", func(t *testing.T) {
		pd := LLMProviderData{Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true, Region: "us-west-2", APIKey: "sk-should-not-exist"}
		err := pd.Validate()
		if err == nil {
			t.Fatal("expected Validate() to reject a stored apiKey on an IRSA-backed credential")
		}
	})

	t.Run("rejects a missing region on an IRSA-backed credential", func(t *testing.T) {
		pd := LLMProviderData{Kind: "bedrock", Slug: "amazon-bedrock", IsIRSABacked: true}
		err := pd.Validate()
		if err == nil {
			t.Fatal("expected Validate() to reject an IRSA-backed credential with no region")
		}
	})

	t.Run("non-IRSA credentials are unaffected: apiKey is still required", func(t *testing.T) {
		pd := LLMProviderData{Kind: "bedrock", Slug: "bedrock-byo"}
		err := pd.Validate()
		if err == nil {
			t.Fatal("expected Validate() to still require apiKey for a non-IRSA-backed credential")
		}
	})
}

// TestLLMProviderData_IsIRSABacked_MarshalUnmarshal pins the new
// Region/IsIRSABacked fields round-trip through JSON (the encrypted
// blob's wire shape) and are omitted when zero-valued, matching every
// other optional field's omitempty convention on this struct.
func TestLLMProviderData_IsIRSABacked_MarshalUnmarshal(t *testing.T) {
	src := LLMProviderData{
		Kind:         "bedrock",
		Slug:         "amazon-bedrock",
		IsIRSABacked: true,
		Region:       "us-west-2",
		Models:       []LLMModelConfig{{ID: "us.anthropic.claude-sonnet-4-6"}},
	}
	data, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal to map failed: %v", err)
	}
	if _, ok := raw["apiKey"]; ok {
		if raw["apiKey"] != "" {
			t.Errorf("apiKey must be empty/absent for an IRSA-backed credential, got %v", raw["apiKey"])
		}
	}
	if raw["region"] != "us-west-2" {
		t.Errorf("region: got %v, want us-west-2", raw["region"])
	}
	if raw["isIRSABacked"] != true {
		t.Errorf("isIRSABacked: got %v, want true", raw["isIRSABacked"])
	}

	var dst LLMProviderData
	if err := json.Unmarshal(data, &dst); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if !dst.IsIRSABacked {
		t.Error("IsIRSABacked should round-trip as true")
	}
	if dst.Region != "us-west-2" {
		t.Errorf("Region: got %q, want us-west-2", dst.Region)
	}

	// A non-IRSA credential must omit both new keys (byte-identical to
	// pre-this-change wire shape — no regression in existing credential
	// payload size/shape).
	plain := LLMProviderData{Kind: "openai", Slug: "openai", APIKey: "sk-test"}
	plainData, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	var plainRaw map[string]interface{}
	if err := json.Unmarshal(plainData, &plainRaw); err != nil {
		t.Fatalf("Unmarshal to map failed: %v", err)
	}
	if _, ok := plainRaw["region"]; ok {
		t.Error("region key should be omitted when empty (omitempty)")
	}
	if _, ok := plainRaw["isIRSABacked"]; ok {
		t.Error("isIRSABacked key should be omitted when false (omitempty)")
	}
}
