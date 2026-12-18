package native

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

// AccountStatus exposes only the fields needed by the console.
type AccountStatus struct {
	ID            string `json:"id"`
	Authenticated bool   `json:"authenticated"`
	Connection    string `json:"connection"`
}

func (a *Adapter) Accounts(ctx context.Context) ([]AccountStatus, error) {
	if a.cfg.UsesLocalToken() && a.cfg.NativeToken() == "" {
		return nil, errors.New("请使用同一 Linux 用户启动 Agent WeChat 服务")
	}
	raw, err := a.doJSON(ctx, http.MethodGet, "/v1/accounts", nil, "")
	if err != nil {
		return nil, errors.New("无法读取 Agent WeChat 账号，请检查服务和本机授权")
	}
	var list struct {
		Items []AccountStatus `json:"items"`
	}
	if json.Unmarshal(raw, &list) != nil || list.Items == nil {
		return nil, errors.New("Agent WeChat 返回的账号列表无效")
	}
	for _, item := range list.Items {
		if !validAccount(item.ID) {
			return nil, errors.New("Agent WeChat 账号 ID 无效")
		}
	}
	return list.Items, nil
}

func validAccount(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\\")
}

// SelectAccount never replaces a configured binding or guesses between active users.
func SelectAccount(items []AccountStatus, id string) (AccountStatus, bool) {
	var chosen AccountStatus
	count := 0
	for _, item := range items {
		if id != "" && item.ID == id {
			return item, true
		}
		if id == "" && (item.Authenticated || len(items) == 1) {
			chosen = item
			count++
		}
	}
	if count != 1 {
		return AccountStatus{}, false
	}
	return chosen, true
}

func (a *Adapter) Account(ctx context.Context) (AccountStatus, error) {
	items, err := a.Accounts(ctx)
	if err != nil {
		return AccountStatus{}, err
	}
	item, ok := SelectAccount(items, a.cfg.AccountID)
	if !ok {
		return AccountStatus{}, errors.New("请确认 Agent WeChat 账号")
	}
	return item, nil
}

func (a *Adapter) CreateLoginAccount(ctx context.Context) (string, error) {
	raw, err := a.doJSON(ctx, http.MethodPost, "/v1/accounts", map[string]string{}, "")
	var item AccountStatus
	if err != nil || json.Unmarshal(raw, &item) != nil || !validAccount(item.ID) {
		return "", errors.New("无法创建账号，请在 Agent WeChat 中创建后刷新")
	}
	return item.ID, nil
}

// Older daemons used status. The current HTTP API returns state.
type loginOperation struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Status string `json:"status"`
}

func (op loginOperation) state() string {
	if op.State != "" {
		return op.State
	}
	return op.Status
}
