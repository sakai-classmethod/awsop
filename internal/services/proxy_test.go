package services

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

const assumeRoleResponseXML = `<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/">
  <AssumeRoleResult>
    <Credentials>
      <AccessKeyId>temporary-access-key</AccessKeyId>
      <SecretAccessKey>temporary-secret-key</SecretAccessKey>
      <SessionToken>temporary-session-token</SessionToken>
      <Expiration>2026-12-16T03:34:35Z</Expiration>
    </Credentials>
  </AssumeRoleResult>
  <ResponseMetadata><RequestId>request-id</RequestId></ResponseMetadata>
</AssumeRoleResponse>`

// startSTSStub answers every request as a successful AssumeRole and reports
// the request line target it received. A forward proxy receives an absolute
// URI, an origin server receives a path.
func startSTSStub(t *testing.T) (serverURL string, requestTargets <-chan string) {
	t.Helper()
	targets := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targets <- r.RequestURI
		w.Header().Set("Content-Type", "text/xml")
		_, _ = io.WriteString(w, assumeRoleResponseXML)
	}))
	t.Cleanup(server.Close)
	return server.URL, targets
}

func isolateAWSEnvironment(t *testing.T) {
	t.Helper()
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("AWS_CONFIG_FILE", missing)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", missing)
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func assumeTestRole(t *testing.T, client *STSClient) {
	t.Helper()
	response, err := client.AssumeRole("arn:aws:iam::123456789012:role/Admin", "awsop-test", 3600, "", "", "")
	if err != nil {
		t.Fatalf("AssumeRole returned error: %v", err)
	}
	credentials := response["Credentials"].(map[string]interface{})
	if got := credentials["AccessKeyId"]; got != "temporary-access-key" {
		t.Errorf("AccessKeyId = %v", got)
	}
}

func TestSTSClient_SendsAssumeRoleThroughConfiguredProxy(t *testing.T) {
	proxyAddress, requestTargets := startSTSStub(t)
	isolateAWSEnvironment(t)
	t.Setenv("AWS_ENDPOINT_URL_STS", "http://sts.awsop.test")

	proxy, err := ParseProxyURL(proxyAddress)
	if err != nil {
		t.Fatalf("ParseProxyURL returned error: %v", err)
	}
	client, err := NewSTSClientWithStaticCredentials("long-term-access-key", "long-term-secret-key", "ap-northeast-1", proxy)
	if err != nil {
		t.Fatalf("NewSTSClientWithStaticCredentials returned error: %v", err)
	}
	assumeTestRole(t, client)

	if target := <-requestTargets; !strings.HasPrefix(target, "http://sts.awsop.test") {
		t.Errorf("proxy received request target %q, want the STS endpoint as an absolute URI", target)
	}
}

func TestSTSClient_WithoutProxySettingConnectsToSTSDirectly(t *testing.T) {
	stsAddress, requestTargets := startSTSStub(t)
	isolateAWSEnvironment(t)
	t.Setenv("AWS_ENDPOINT_URL_STS", stsAddress)

	client, err := NewSTSClientWithStaticCredentials("long-term-access-key", "long-term-secret-key", "ap-northeast-1", nil)
	if err != nil {
		t.Fatalf("NewSTSClientWithStaticCredentials returned error: %v", err)
	}
	assumeTestRole(t, client)

	if target := <-requestTargets; !strings.HasPrefix(target, "/") {
		t.Errorf("STS received request target %q, want a direct (origin-form) request", target)
	}
}

func TestParseProxyURL_AcceptsSupportedSchemes(t *testing.T) {
	for _, raw := range []string{
		"http://proxy.example.com:8080",
		"https://proxy.example.com:8443",
		"socks5://proxy.example.com:1080",
		"socks5h://proxy.example.com:1080",
	} {
		proxy, err := ParseProxyURL(raw)
		if err != nil {
			t.Errorf("ParseProxyURL(%q) returned error: %v", raw, err)
			continue
		}
		if proxy.String() != raw {
			t.Errorf("ParseProxyURL(%q) = %q", raw, proxy)
		}
	}
}

func TestParseProxyURL_EmptyMeansNoProxySetting(t *testing.T) {
	proxy, err := ParseProxyURL("")
	if err != nil || proxy != nil {
		t.Fatalf("ParseProxyURL(\"\") = (%v, %v), want (nil, nil)", proxy, err)
	}
}

func TestParseProxyURL_RejectsUnusableValues(t *testing.T) {
	for _, raw := range []string{
		"proxy.example.com:1080",
		"ftp://proxy.example.com:21",
		"socks4://proxy.example.com:1080",
		"socks5://",
	} {
		if proxy, err := ParseProxyURL(raw); err == nil {
			t.Errorf("ParseProxyURL(%q) = %q, want error", raw, proxy)
		}
	}
}
