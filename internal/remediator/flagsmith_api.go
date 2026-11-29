package remediator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type AdminClient struct {
	baseURL    string
	mgmtToken  string
	envKey     string
	httpClient *http.Client
}

func NewAdminClient(baseURL, mgmtToken, envKey string) *AdminClient {
	if baseURL == "" {
		baseURL = "http://localhost:8000/api/v1/"
	}
	if !strings.HasSuffix(baseURL, "/") {
		baseURL += "/"
	}
	return &AdminClient{
		baseURL:    baseURL,
		mgmtToken:  mgmtToken,
		envKey:     envKey,
		httpClient: &http.Client{Timeout: 5 * time.Second},
	}
}

type paginatedProjects struct {
	Results []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"results"`
}

type paginatedFeatures struct {
	Results []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"results"`
}

type paginatedFeatureStates struct {
	Results []struct {
		ID      int  `json:"id"`
		Feature int  `json:"feature"`
		Enabled bool `json:"enabled"`
	} `json:"results"`
}

// DisableFeature locates the feature state in the target environment and sets enabled=false.
func (a *AdminClient) DisableFeature(ctx context.Context, flagName string) error {
	projectID, err := a.findFirstProjectID(ctx)
	if err != nil {
		return err
	}
	featureID, err := a.findFeatureID(ctx, projectID, flagName)
	if err != nil {
		return err
	}
	stateID, err := a.findFeatureStateID(ctx, featureID)
	if err != nil {
		return err
	}

	payload := map[string]any{"enabled": false}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%senvironments/%s/featurestates/%d/", a.baseURL, a.envKey, stateID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+a.mgmtToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		respBytes, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("flagsmith disable failed (%d): %s", resp.StatusCode, string(respBytes))
	}
	return nil
}

func (a *AdminClient) getJSON(ctx context.Context, url string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+a.mgmtToken)
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GET %s failed (%d): %s", url, resp.StatusCode, string(b))
	}
	return json.NewDecoder(resp.Body).Decode(target)
}

func (a *AdminClient) findFirstProjectID(ctx context.Context) (int, error) {
	var projects []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	if err := a.getJSON(ctx, a.baseURL+"projects/", &projects); err != nil {
		return 0, err
	}
	if len(projects) == 0 {
		return 0, fmt.Errorf("no projects found in flagsmith")
	}
	return projects[0].ID, nil
}

func (a *AdminClient) findFeatureID(ctx context.Context, projectID int, flagName string) (int, error) {
	var out paginatedFeatures
	url := fmt.Sprintf("%sprojects/%d/features/?search=%s", a.baseURL, projectID, flagName)
	if err := a.getJSON(ctx, url, &out); err != nil {
		return 0, err
	}
	for _, f := range out.Results {
		if f.Name == flagName {
			return f.ID, nil
		}
	}
	return 0, fmt.Errorf("feature %q not found", flagName)
}

func (a *AdminClient) findFeatureStateID(ctx context.Context, featureID int) (int, error) {
	var out paginatedFeatureStates
	url := fmt.Sprintf("%senvironments/%s/featurestates/?feature=%d", a.baseURL, a.envKey, featureID)
	if err := a.getJSON(ctx, url, &out); err != nil {
		return 0, err
	}
	if len(out.Results) == 0 {
		return 0, fmt.Errorf("featurestate for feature %d not found", featureID)
	}
	return out.Results[0].ID, nil
}
