package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGetProfile_Success(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config")

	content := `[profile production]
role_arn = arn:aws:iam::123456789012:role/MyRole
region = ap-northeast-1
source_profile = default
external_id = ext-123
mfa_serial = arn:aws:iam::123456789012:mfa/user
awsop_op_item = AWS production
awsop_op_vault = Engineering
`
	if err := os.WriteFile(configFile, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	pm := NewProfileManager(configFile)
	profile, err := pm.GetProfile("production")
	if err != nil {
		t.Fatalf("GetProfile returned error: %v", err)
	}

	if profile.Name != "production" {
		t.Errorf("Name: got %q, want %q", profile.Name, "production")
	}
	if profile.RoleARN != "arn:aws:iam::123456789012:role/MyRole" {
		t.Errorf("RoleARN: got %q, want %q", profile.RoleARN, "arn:aws:iam::123456789012:role/MyRole")
	}
	if profile.Region != "ap-northeast-1" {
		t.Errorf("Region: got %q, want %q", profile.Region, "ap-northeast-1")
	}
	if profile.SourceProfile != "default" {
		t.Errorf("SourceProfile: got %q, want %q", profile.SourceProfile, "default")
	}
	if profile.ExternalID != "ext-123" {
		t.Errorf("ExternalID: got %q, want %q", profile.ExternalID, "ext-123")
	}
	if profile.MFASerial != "arn:aws:iam::123456789012:mfa/user" {
		t.Errorf("MFASerial: got %q, want %q", profile.MFASerial, "arn:aws:iam::123456789012:mfa/user")
	}
	if profile.OpItem != "AWS production" {
		t.Errorf("OpItem: got %q, want %q", profile.OpItem, "AWS production")
	}
	if profile.OpVault != "Engineering" {
		t.Errorf("OpVault: got %q, want %q", profile.OpVault, "Engineering")
	}
}

func TestGetProfile_NotFound(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config")

	content := `[profile production]
role_arn = arn:aws:iam::123456789012:role/MyRole
`
	if err := os.WriteFile(configFile, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	pm := NewProfileManager(configFile)
	_, err := pm.GetProfile("nonexistent")
	if err == nil {
		t.Fatal("expected error for missing profile, got nil")
	}
}

func TestListProfiles_Success(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config")

	content := `[default]
region = us-east-1

[profile staging]
role_arn = arn:aws:iam::111111111111:role/Staging

[profile production]
role_arn = arn:aws:iam::222222222222:role/Production
`
	if err := os.WriteFile(configFile, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}

	pm := NewProfileManager(configFile)
	profiles, err := pm.ListProfiles()
	if err != nil {
		t.Fatalf("ListProfiles returned error: %v", err)
	}

	if len(profiles) != 3 {
		t.Fatalf("expected 3 profiles, got %d: %v", len(profiles), profiles)
	}

	// Check that all expected profiles are present.
	want := map[string]bool{"default": false, "staging": false, "production": false}
	for _, p := range profiles {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected profile: %q", p)
		} else {
			want[p] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("expected profile %q not found in result", name)
		}
	}
}

func TestGetProfile_InheritsOpItemFromAwsopSection(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config")
	content := `[awsop]
awsop_op_item = AWS shared
awsop_op_vault = Employee

[profile production]
role_arn = arn:aws:iam::123456789012:role/MyRole

[profile staging]
role_arn = arn:aws:iam::123456789012:role/MyRole
awsop_op_item = AWS staging
awsop_op_vault = Staging
`
	if err := os.WriteFile(configFile, []byte(content), 0o644); err != nil {
		t.Fatalf("failed to write config file: %v", err)
	}
	pm := NewProfileManager(configFile)

	production, err := pm.GetProfile("production")
	if err != nil {
		t.Fatalf("GetProfile returned error: %v", err)
	}
	if production.OpItem != "AWS shared" || production.OpVault != "Employee" {
		t.Errorf("production op item = (%q, %q), want the [awsop] values", production.OpItem, production.OpVault)
	}

	staging, err := pm.GetProfile("staging")
	if err != nil {
		t.Fatalf("GetProfile returned error: %v", err)
	}
	if staging.OpItem != "AWS staging" || staging.OpVault != "Staging" {
		t.Errorf("staging op item = (%q, %q), want the profile's own values", staging.OpItem, staging.OpVault)
	}

	profiles, err := pm.ListProfiles()
	if err != nil {
		t.Fatalf("ListProfiles returned error: %v", err)
	}
	for _, p := range profiles {
		if p == "awsop" {
			t.Errorf("ListProfiles = %v, [awsop] is settings, not a profile", profiles)
		}
	}
}

func TestGetProfile_ProxyFallsBackToAwsopSectionAndProfileOverrides(t *testing.T) {
	content := `[awsop]
awsop_proxy = socks5://proxy.example.com:1080

[profile production]
role_arn = arn:aws:iam::123456789012:role/Production

[profile staging]
role_arn = arn:aws:iam::123456789012:role/Staging
awsop_proxy = http://standby.example.com:8080
`
	configFile := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewProfileManager(configFile)

	production, err := manager.GetProfile("production")
	if err != nil {
		t.Fatalf("GetProfile(production) returned error: %v", err)
	}
	if production.Proxy != "socks5://proxy.example.com:1080" {
		t.Errorf("production proxy = %q, want the [awsop] value", production.Proxy)
	}

	staging, err := manager.GetProfile("staging")
	if err != nil {
		t.Fatalf("GetProfile(staging) returned error: %v", err)
	}
	if staging.Proxy != "http://standby.example.com:8080" {
		t.Errorf("staging proxy = %q, want the profile value", staging.Proxy)
	}
}

func TestGetProfile_NoProxySetting(t *testing.T) {
	content := `[profile production]
role_arn = arn:aws:iam::123456789012:role/Production
`
	configFile := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	production, err := NewProfileManager(configFile).GetProfile("production")
	if err != nil {
		t.Fatalf("GetProfile returned error: %v", err)
	}
	if production.Proxy != "" {
		t.Errorf("proxy = %q, want empty", production.Proxy)
	}
}
