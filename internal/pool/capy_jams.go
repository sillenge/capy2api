package pool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"
)

func (c *capyClient) appJSON(ctx context.Context, method, path string, body any) (map[string]any, error) {
	data, _, err := c.app(ctx, method, path, body, true)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		return nil, errors.New("上游返回了无效 JSON")
	}
	return out, nil
}

func (c *capyClient) createJam(ctx context.Context, prompt, title, model string) (string, error) {
	org, err := c.organization(ctx)
	if err != nil {
		return "", err
	}
	jam := newJamID()
	device := map[string]any{"deviceId": c.device.ID, "workspace": map[string]any{"kind": "worktree"}}
	body := map[string]any{"jamId": jam, "requestId": "relay_" + randomHex(16), "message": prompt, "model": map[string]any{"modelId": model}, "device": device, "clientSurface": "desktop", "clientFeatures": []string{"message-edit", "visual", "ads-models"}, "title": title}
	res, err := c.appJSON(ctx, "POST", "/orgs/"+url.PathEscape(org)+"/jams", body)
	if err != nil {
		return "", err
	}
	if id, _ := res["id"].(string); id != "" {
		return id, nil
	}
	return jam, nil
}

func (c *capyClient) getJam(ctx context.Context, id string) (map[string]any, int, error) {
	org, e := c.organization(ctx)
	if e != nil {
		return nil, 0, e
	}
	b, status, e := c.app(ctx, "GET", "/orgs/"+url.PathEscape(org)+"/jams/"+url.PathEscape(id), nil, true)
	if e != nil {
		return nil, status, e
	}
	var out map[string]any
	if json.Unmarshal(b, &out) != nil {
		return nil, status, errors.New("上游 jam 状态无效")
	}
	return out, status, nil
}

func (c *capyClient) events(ctx context.Context, id string, limit int) ([]capyEvent, int, error) {
	org, e := c.organization(ctx)
	if e != nil {
		return nil, 0, e
	}
	path := "/orgs/" + url.PathEscape(org) + "/jams/" + url.PathEscape(id) + "/events?limit=" + fmt.Sprint(limit)
	var all []capyEvent
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 50; page++ {
		endpoint := path
		if cursor != "" {
			endpoint += "&cursor=" + url.QueryEscape(cursor)
		}
		b, status, err := c.app(ctx, "GET", endpoint, nil, true)
		if err != nil {
			return nil, status, err
		}
		var out struct {
			Items  []capyEvent `json:"items"`
			Cursor string      `json:"cursor"`
		}
		if json.Unmarshal(b, &out) != nil || out.Items == nil {
			if json.Unmarshal(b, &out.Items) != nil || out.Items == nil {
				return nil, status, errors.New("上游 jam 事件格式无效")
			}
		}
		all = append(all, out.Items...)
		cursor = out.Cursor
		if cursor == "" || seen[cursor] || len(out.Items) == 0 {
			return all, status, nil
		}
		seen[cursor] = true
	}
	return nil, 502, errors.New("上游对话事件分页过多")
}

func (c *capyClient) sendMessage(ctx context.Context, id, text, model string) (map[string]any, int, error) {
	org, e := c.organization(ctx)
	if e != nil {
		return nil, 0, e
	}
	body := map[string]any{"text": text}
	if model != "" {
		body["model"] = map[string]any{"modelId": model}
	}
	b, status, e := c.app(ctx, "POST", "/orgs/"+url.PathEscape(org)+"/jams/"+url.PathEscape(id)+"/message", body, true)
	if e != nil {
		return nil, status, e
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out, status, nil
}

func (c *capyClient) archive(ctx context.Context, id string) error {
	org, e := c.organization(ctx)
	if e != nil {
		return e
	}
	_, _, e = c.app(ctx, "POST", "/orgs/"+url.PathEscape(org)+"/jams/archive", map[string]any{"jamIds": []string{id}}, true)
	return e
}

func newJamID() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	b := randomBytes(16)
	now := uint64(time.Now().UnixMilli())
	head := make([]byte, 10)
	for i := 9; i >= 0; i-- {
		head[i] = alphabet[now&31]
		now >>= 5
	}
	tail := make([]byte, 16)
	for i := range tail {
		tail[i] = alphabet[int(b[i])%32]
	}
	return "jam_" + string(head) + string(tail)
}
