package app

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sakai-classmethod/awsop/internal/services"
)

// OnePasswordClientAPI defines the 1Password operations used by the manager.
type OnePasswordClientAPI interface {
	CheckAvailability() bool
	RunAWSCommand([]string) (map[string]interface{}, error)
	GetItemCredentials(item, vault string) (string, string, error)
	GetItemOTP(item, vault string) (string, error)
}

// STSClientAPI defines the STS operation used by the manager.
type STSClientAPI interface {
	AssumeRole(roleARN, roleSessionName string, durationSeconds int32, externalID, mfaSerial, mfaToken string) (map[string]interface{}, error)
}

// AssumeRoleParams contains all inputs used to select and execute an
// AssumeRole credential path.
type AssumeRoleParams struct {
	RoleARN       string
	SessionName   string
	Duration      int
	Region        string
	Profile       string
	ExternalID    string
	MFASerial     string
	MFAToken      string
	SourceProfile string
	OpItem        string
	OpVault       string
	// Proxy is the awsop-specific proxy for STS calls. nil leaves the choice
	// to the environment (HTTPS_PROXY etc.).
	Proxy *url.URL

	OnWaitingForNextOTP func()
}

// CredentialPath is the way AssumeRole obtains the caller's identity.
type CredentialPath int

const (
	// PathOpPlugin runs the AWS CLI through the 1Password shell plugin.
	PathOpPlugin CredentialPath = iota
	// PathMFAToken calls STS with ambient credentials and a user-supplied MFA token.
	PathMFAToken
	// PathOpItem calls STS with the long-term key and TOTP read from a 1Password item.
	PathOpItem
)

// Path selects the credential path. The plugin path cannot serve two cases:
// its GetSessionToken session caps role chaining at 3600 seconds, and the AWS
// CLI it runs is a separate process that does not take the awsop proxy setting
// (nor any SOCKS proxy). Both move to the 1Password item path.
func (p AssumeRoleParams) Path() CredentialPath {
	switch {
	case p.MFAToken != "":
		return PathMFAToken
	case p.MFASerial != "" && (p.Duration > 3600 || p.Proxy != nil):
		return PathOpItem
	default:
		return PathOpPlugin
	}
}

// Validate reports settings that rule out the selected path before anything
// external is called.
func (p AssumeRoleParams) Validate() error {
	const proxyNeedsDirectPath = "プロキシ経由で取得するには、プロファイルに mfa_serial を、プロファイルか [awsop] セクションに awsop_op_item を設定するか、-m で MFA トークンを指定してください（1Password プラグインが実行する AWS CLI にはプロキシ設定を渡せません）"

	switch p.Path() {
	case PathMFAToken:
		if p.MFASerial == "" {
			return fmt.Errorf("プロファイルに mfa_serial が定義されていません")
		}
	case PathOpItem:
		if p.OpItem != "" {
			return nil
		}
		if p.Duration > 3600 {
			return fmt.Errorf("MFA セッション（role chaining）経由では 3600 秒が上限です。~/.aws/config のプロファイルか [awsop] セクションに awsop_op_item を設定するか、-m で MFA トークンを指定してください")
		}
		return errors.New(proxyNeedsDirectPath)
	case PathOpPlugin:
		if p.Proxy != nil {
			return errors.New(proxyNeedsDirectPath)
		}
	}
	return nil
}

// CredentialsManager orchestrates credential retrieval via 1Password or STS.
type CredentialsManager struct {
	OnePasswordClient OnePasswordClientAPI
	STSClient         STSClientAPI

	newSTSClient                      func(region string, proxy *url.URL) (STSClientAPI, error)
	newSTSClientWithSharedProfile     func(profileName, region string, proxy *url.URL) (STSClientAPI, error)
	newSTSClientWithStaticCredentials func(accessKeyID, secretAccessKey, region string, proxy *url.URL) (STSClientAPI, error)
	waitForNextOTPWindow              func()
}

// AWS virtual MFA devices always use 30-second TOTP steps.
const otpStep = 30 * time.Second

func sleepUntilNextOTPWindow() {
	now := time.Now()
	time.Sleep(now.Truncate(otpStep).Add(otpStep).Sub(now) + time.Second)
}

// NewCredentialsManager creates a CredentialsManager with a OnePasswordClient.
// STSClient is nil and created lazily when needed for MFA path.
func NewCredentialsManager() *CredentialsManager {
	return &CredentialsManager{
		OnePasswordClient: services.NewOnePasswordClient(),
		newSTSClient: func(region string, proxy *url.URL) (STSClientAPI, error) {
			return services.NewSTSClient(region, proxy)
		},
		newSTSClientWithSharedProfile: func(profileName, region string, proxy *url.URL) (STSClientAPI, error) {
			return services.NewSTSClientWithSharedProfile(profileName, region, proxy)
		},
		newSTSClientWithStaticCredentials: func(accessKeyID, secretAccessKey, region string, proxy *url.URL) (STSClientAPI, error) {
			return services.NewSTSClientWithStaticCredentials(accessKeyID, secretAccessKey, region, proxy)
		},
		waitForNextOTPWindow: sleepUntilNextOTPWindow,
	}
}

// GetCachedCredentials checks environment variables for cached credentials
// that are still valid for at least minTTL. Returns nil if not found or expired.
func (m *CredentialsManager) GetCachedCredentials(profile string, region string, minTTL time.Duration) *Credentials {
	if minTTL == 0 {
		minTTL = 5 * time.Minute
	}

	// AWSOP_PROFILE must match profile
	cachedProfile := os.Getenv("AWSOP_PROFILE")
	if cachedProfile == "" || cachedProfile != profile {
		return nil
	}

	// All required environment variables must be set
	accessKeyID := os.Getenv("AWS_ACCESS_KEY_ID")
	secretAccessKey := os.Getenv("AWS_SECRET_ACCESS_KEY")
	sessionToken := os.Getenv("AWS_SESSION_TOKEN")
	expirationStr := os.Getenv("AWSOP_EXPIRATION")

	if accessKeyID == "" || secretAccessKey == "" || sessionToken == "" || expirationStr == "" {
		return nil
	}

	// Parse expiration as RFC3339/ISO8601
	expiration, err := time.Parse(time.RFC3339, expirationStr)
	if err != nil {
		return nil
	}

	// Check if expired (expiration <= now + minTTL)
	if !expiration.After(time.Now().Add(minTTL)) {
		return nil
	}

	// Determine region: param > AWS_REGION > AWS_DEFAULT_REGION > default
	resolvedRegion := region
	if resolvedRegion == "" {
		resolvedRegion = os.Getenv("AWS_REGION")
	}
	if resolvedRegion == "" {
		resolvedRegion = os.Getenv("AWS_DEFAULT_REGION")
	}
	if resolvedRegion == "" {
		resolvedRegion = "ap-northeast-1"
	}

	return &Credentials{
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		SessionToken:    sessionToken,
		Expiration:      expiration,
		Region:          resolvedRegion,
		Profile:         profile,
	}
}

// AssumeRole obtains temporary credentials by assuming an IAM role through the
// path selected from params.
func (m *CredentialsManager) AssumeRole(params AssumeRoleParams) (*Credentials, error) {
	if err := params.Validate(); err != nil {
		return nil, err
	}

	var response map[string]interface{}
	var err error

	switch params.Path() {
	case PathMFAToken:
		stsClient := m.STSClient
		if stsClient == nil {
			if params.SourceProfile != "" {
				stsClient, err = m.createSTSClientWithSharedProfile(params.SourceProfile, params.Region, params.Proxy)
			} else {
				stsClient, err = m.createSTSClient(params.Region, params.Proxy)
			}
			if err != nil {
				return nil, fmt.Errorf("STSクライアントの作成に失敗しました: %w", err)
			}
		}
		response, err = stsClient.AssumeRole(
			params.RoleARN,
			params.SessionName,
			int32(params.Duration),
			params.ExternalID,
			params.MFASerial,
			params.MFAToken,
		)
		if err != nil {
			return nil, err
		}

	case PathOpItem:
		if !m.OnePasswordClient.CheckAvailability() {
			return nil, fmt.Errorf("1Password CLIが見つかりません。opコマンドをインストールしてください")
		}

		accessKeyID, secretAccessKey, credentialsErr := m.OnePasswordClient.GetItemCredentials(params.OpItem, params.OpVault)
		if credentialsErr != nil {
			return nil, credentialsErr
		}
		otp, otpErr := m.OnePasswordClient.GetItemOTP(params.OpItem, params.OpVault)
		if otpErr != nil {
			return nil, otpErr
		}

		stsClient, clientErr := m.createSTSClientWithStaticCredentials(accessKeyID, secretAccessKey, params.Region, params.Proxy)
		if clientErr != nil {
			return nil, fmt.Errorf("STSクライアントの作成に失敗しました: %w", clientErr)
		}
		assumeWithOTP := func(otp string) (map[string]interface{}, error) {
			return stsClient.AssumeRole(
				params.RoleARN,
				params.SessionName,
				int32(params.Duration),
				params.ExternalID,
				params.MFASerial,
				otp,
			)
		}
		response, err = assumeWithOTP(otp)
		// AWS rejects a TOTP code that was already used, and the 1Password AWS
		// plugin (other awsop profiles sharing the MFA device) consumes the same
		// code. The next window's code is unused, so one retry is enough.
		if errors.Is(err, services.ErrMFACodeRejected) {
			if params.OnWaitingForNextOTP != nil {
				params.OnWaitingForNextOTP()
			}
			m.waitUntilNextOTPWindow()
			otp, otpErr = m.OnePasswordClient.GetItemOTP(params.OpItem, params.OpVault)
			if otpErr != nil {
				return nil, otpErr
			}
			response, err = assumeWithOTP(otp)
		}
		if err != nil {
			return nil, err
		}

	case PathOpPlugin:
		if !m.OnePasswordClient.CheckAvailability() {
			return nil, fmt.Errorf("1Password CLIが見つかりません。opコマンドをインストールしてください")
		}

		command := []string{
			"sts", "assume-role",
			"--role-arn", params.RoleARN,
			"--role-session-name", params.SessionName,
			"--duration-seconds", strconv.Itoa(params.Duration),
		}
		if params.ExternalID != "" {
			command = append(command, "--external-id", params.ExternalID)
		}

		response, err = m.OnePasswordClient.RunAWSCommand(command)
		if err != nil {
			return nil, err
		}
	}

	// Extract credentials from response
	credsRaw, ok := response["Credentials"]
	if !ok {
		return nil, fmt.Errorf("レスポンスにCredentialsフィールドがありません")
	}

	credsMap, ok := credsRaw.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("Credentialsフィールドの型が不正です")
	}

	accessKeyID, _ := credsMap["AccessKeyId"].(string)
	secretAccessKey, _ := credsMap["SecretAccessKey"].(string)
	sessionToken, _ := credsMap["SessionToken"].(string)

	// Parse Expiration (string in ISO 8601 format)
	var expiration time.Time
	switch v := credsMap["Expiration"].(type) {
	case string:
		parsed, parseErr := time.Parse(time.RFC3339, v)
		if parseErr != nil {
			return nil, fmt.Errorf("expiration の解析に失敗しました: %w", parseErr)
		}
		expiration = parsed
	default:
		return nil, fmt.Errorf("Expirationフィールドの型が不正です")
	}

	// Determine region
	resolvedRegion := params.Region
	if resolvedRegion == "" {
		resolvedRegion = "ap-northeast-1"
	}

	return &Credentials{
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		SessionToken:    sessionToken,
		Expiration:      expiration,
		Region:          resolvedRegion,
		Profile:         params.Profile,
	}, nil
}

func (m *CredentialsManager) waitUntilNextOTPWindow() {
	if m.waitForNextOTPWindow != nil {
		m.waitForNextOTPWindow()
		return
	}
	sleepUntilNextOTPWindow()
}

func (m *CredentialsManager) createSTSClient(region string, proxy *url.URL) (STSClientAPI, error) {
	if m.newSTSClient != nil {
		return m.newSTSClient(region, proxy)
	}
	return services.NewSTSClient(region, proxy)
}

func (m *CredentialsManager) createSTSClientWithSharedProfile(profileName, region string, proxy *url.URL) (STSClientAPI, error) {
	if m.newSTSClientWithSharedProfile != nil {
		return m.newSTSClientWithSharedProfile(profileName, region, proxy)
	}
	return services.NewSTSClientWithSharedProfile(profileName, region, proxy)
}

func (m *CredentialsManager) createSTSClientWithStaticCredentials(accessKeyID, secretAccessKey, region string, proxy *url.URL) (STSClientAPI, error) {
	if m.newSTSClientWithStaticCredentials != nil {
		return m.newSTSClientWithStaticCredentials(accessKeyID, secretAccessKey, region, proxy)
	}
	return services.NewSTSClientWithStaticCredentials(accessKeyID, secretAccessKey, region, proxy)
}

// FormatExportCommands returns shell export commands for the given credentials.
func (m *CredentialsManager) FormatExportCommands(creds *Credentials) string {
	lines := []string{
		"export AWS_ACCESS_KEY_ID=" + creds.AccessKeyID,
		"export AWS_SECRET_ACCESS_KEY=" + creds.SecretAccessKey,
		"export AWS_SESSION_TOKEN=" + creds.SessionToken,
		"export AWS_REGION=" + creds.Region,
		"export AWS_DEFAULT_REGION=" + creds.Region,
		"export AWSOP_PROFILE=" + creds.Profile,
		"export AWSOP_EXPIRATION=" + creds.Expiration.Format(time.RFC3339),
	}
	return strings.Join(lines, "\n")
}

// FormatUnsetCommands returns shell unset commands to clear credential variables.
func (m *CredentialsManager) FormatUnsetCommands() string {
	lines := []string{
		"unset AWS_ACCESS_KEY_ID",
		"unset AWS_SECRET_ACCESS_KEY",
		"unset AWS_SESSION_TOKEN",
		"unset AWS_REGION",
		"unset AWS_DEFAULT_REGION",
		"unset AWSOP_PROFILE",
		"unset AWSOP_EXPIRATION",
	}
	return strings.Join(lines, "\n")
}
