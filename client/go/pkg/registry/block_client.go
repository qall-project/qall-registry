package registry

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxBlockSizeBytes = 128 * 1024 * 1024 // 128 MiB

type BlockRegistryAuth struct {
	Token       string
	Username    string
	Password    string
	HeaderName  string
	HeaderValue string
}

type BlockClient struct {
	baseURI    string
	auth       *BlockRegistryAuth
	httpClient *http.Client
}

func NewBlockClient(baseURI string, auth *BlockRegistryAuth, timeout time.Duration) (*BlockClient, error) {
	cleanURI := strings.TrimRight(strings.TrimSpace(baseURI), "/")
	if cleanURI == "" {
		return nil, fmt.Errorf("block registry: base URI is required")
	}

	parsed, err := url.Parse(cleanURI)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("block registry: invalid base URI %q (expected http:// or https://)", baseURI)
	}

	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	return &BlockClient{
		baseURI: cleanURI,
		auth:    auth,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}, nil
}

func (c *BlockClient) BaseURI() string {
	return c.baseURI
}

// GetBlock fetches a raw content-addressed block from block-registry-service.
// Verify the exact route path against block-registry-service's HTTP router.
func (c *BlockClient) GetBlock(ctx context.Context, hash string) ([]byte, error) {
	if hash == "" || strings.ContainsAny(hash, `/\`) || hash == "." || hash == ".." {
		return nil, fmt.Errorf("block registry: invalid block hash %q", hash)
	}

	endpoint := c.baseURI + "/v1/blocks/" + url.PathEscape(hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build request for block %s: %w", hash, err)
	}

	c.applyAuth(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get block %s: %w", hash, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("get block %s: HTTP %d: %s", hash, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBlockSizeBytes+1))

	if err != nil {
		return nil, fmt.Errorf("read block %s body: %w", hash, err)
	}

	if int64(len(data)) > maxBlockSizeBytes {
		return nil, fmt.Errorf("block %s exceeds max size (%d bytes)", hash, maxBlockSizeBytes)
	}

	return data, nil
}

func (c *BlockClient) applyAuth(req *http.Request) {
	if c.auth == nil {
		return
	}

	if c.auth.HeaderName != "" && c.auth.HeaderValue != "" {
		req.Header.Set(c.auth.HeaderName, c.auth.HeaderValue)
		return
	}

	if c.auth.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.auth.Token)
		return
	}

	if c.auth.Username != "" || c.auth.Password != "" {
		req.SetBasicAuth(c.auth.Username, c.auth.Password)
	}
}
