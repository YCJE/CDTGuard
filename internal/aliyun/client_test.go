package aliyun

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"cdtguard/internal/domain"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(body any) *http.Response {
	var raw []byte
	switch v := body.(type) {
	case string:
		raw = []byte(v)
	default:
		raw, _ = json.Marshal(v)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(raw))),
		Request:    &http.Request{},
	}
}

func newTestClient(rt http.RoundTripper) *Client {
	return NewClient().WithHTTPClient(&http.Client{Transport: rt})
}

func TestGetInstancesChunksIDsAndRequestsMaxResults(t *testing.T) {
	ids := make([]string, 0, 150)
	for i := 0; i < 150; i++ {
		ids = append(ids, "i-"+strings.Repeat("0", 3)+string(rune('a'+i%26))+string(rune('0'+i/26)))
	}
	var mu sync.Mutex
	calls := 0
	sizes := []int{}
	maxResults := []string{}
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.Form.Get("Action") != "DescribeInstances" {
			t.Fatalf("unexpected action %q", r.Form.Get("Action"))
		}
		var chunk []string
		if err := json.Unmarshal([]byte(r.Form.Get("InstanceIds")), &chunk); err != nil {
			t.Fatalf("instance ids payload: %v", err)
		}
		mu.Lock()
		calls++
		sizes = append(sizes, len(chunk))
		maxResults = append(maxResults, r.Form.Get("MaxResults"))
		call := calls
		mu.Unlock()
		return jsonResponse(map[string]any{"Instances": map[string]any{"Instance": []any{
			map[string]any{"InstanceId": "i-returned", "Status": "Running", "InternetChargeType": "PayByTraffic"},
		}}, "Marker": call}), nil
	}))
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}
	infos, err := client.GetInstances(context.Background(), cred, "cn-hangzhou", ids)
	if err != nil {
		t.Fatalf("get instances: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("expected one instance per chunk, got %d", len(infos))
	}
	if calls != 2 || len(sizes) != 2 || sizes[0] != 100 || sizes[1] != 50 {
		t.Fatalf("expected chunks of 100 and 50, calls=%d sizes=%v", calls, sizes)
	}
	for _, m := range maxResults {
		if m != "100" {
			t.Fatalf("MaxResults must be 100, got %q", m)
		}
	}
}

func TestTrafficAggregatesByScopeAndCaches(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		if r.Form.Get("Action") != "ListCdtInternetTraffic" {
			t.Fatalf("unexpected action %q", r.Form.Get("Action"))
		}
		one := float64(1024 * 1024 * 1024)
		return jsonResponse(map[string]any{"TrafficDetails": []any{
			map[string]any{"BusinessRegionId": "cn-hangzhou", "Traffic": one},
			map[string]any{"BusinessRegionId": "cn-beijing", "Traffic": one * 2},
			map[string]any{"BusinessRegionId": "cn-hongkong", "Traffic": one * 4},
		}}), nil
	}))
	cred := Credentials{SiteType: domain.SiteChina, AccessKeyID: "AK", AccessKeySecret: "SK"}
	china, err := client.GetTraffic(context.Background(), cred, domain.ScopeChina)
	if err != nil {
		t.Fatalf("china traffic: %v", err)
	}
	if china.UsedGB != 3 || china.ByRegion["cn-hangzhou"] != 1 || china.ByRegion["cn-hongkong"] != 0 {
		t.Fatalf("unexpected china result: %#v", china)
	}
	intl, err := client.GetTraffic(context.Background(), cred, domain.ScopeInternational)
	if err != nil {
		t.Fatalf("international traffic: %v", err)
	}
	if intl.UsedGB != 4 || intl.ByRegion["cn-hongkong"] != 4 {
		t.Fatalf("unexpected international result: %#v", intl)
	}
	if calls != 1 {
		t.Fatalf("expected one CDT API call due to shared cache, got %d", calls)
	}
}

func TestEvaluateEligibility(t *testing.T) {
	cases := []struct {
		name     string
		info     InstanceInfo
		eligible bool
	}{
		{"pay by traffic", InstanceInfo{NetworkType: "vpc", InternetChargeType: "PayByTraffic"}, true},
		{"bandwidth", InstanceInfo{NetworkType: "vpc", InternetChargeType: "PayByBandwidth"}, false},
		{"classic network", InstanceInfo{NetworkType: "classic", InternetChargeType: "PayByTraffic"}, false},
		{"eip empty charge", InstanceInfo{NetworkType: "vpc", PublicIP: "203.0.113.1"}, true},
		{"no public ip", InstanceInfo{NetworkType: "vpc"}, false},
	}
	for _, tc := range cases {
		got, reason := EvaluateEligibility(tc.info)
		if got != tc.eligible {
			t.Fatalf("%s: eligible=%v reason=%q, want %v", tc.name, got, reason, tc.eligible)
		}
		if reason == "" {
			t.Fatalf("%s: expected a human-readable reason", tc.name)
		}
	}
}

func TestParseInstancesMapsFields(t *testing.T) {
	result := map[string]any{"Instances": map[string]any{"Instance": []any{
		map[string]any{
			"InstanceId": "i-abc", "InstanceName": "web-1", "Status": "Running", "InstanceType": "ecs.c7.large",
			"InstanceChargeType": "PostPaid", "InternetChargeType": "PayByTraffic", "InstanceNetworkType": "vpc",
			"PublicIpAddress": map[string]any{"IpAddress": []any{"203.0.113.5"}},
			"VpcAttributes":   map[string]any{},
		},
		map[string]any{
			"InstanceId": "i-def", "Status": "Stopped", "InternetChargeType": "PayByBandwidth",
			"EipAddress": map[string]any{"IpAddress": "198.51.100.9"},
		},
	}}}
	items := parseInstances(result, "cn-hangzhou")
	if len(items) != 2 {
		t.Fatalf("expected 2 instances, got %d", len(items))
	}
	first := items[0]
	if first.InstanceID != "i-abc" || first.Name != "web-1" || first.Status != domain.StatusRunning || first.PublicIP != "203.0.113.5" || !first.CDTEligible || first.NetworkType != "vpc" {
		t.Fatalf("unexpected first instance: %#v", first)
	}
	second := items[1]
	if second.PublicIP != "198.51.100.9" || second.CDTEligible {
		t.Fatalf("bandwidth instance must be ineligible: %#v", second)
	}
}

func TestInstanceBillsPaginationAndAggregation(t *testing.T) {
	page := 0
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		if r.Form.Get("Action") != "DescribeInstanceBill" {
			t.Fatalf("unexpected action %q", r.Form.Get("Action"))
		}
		page++
		if page == 1 {
			return jsonResponse(map[string]any{"Data": map[string]any{
				"NextToken": "p2",
				"Items": []any{
					map[string]any{"InstanceID": "i-1", "PretaxAmount": "1.25", "Currency": "CNY"},
					map[string]any{"InstanceID": "i-1", "PretaxAmount": float64(2.5)},
					map[string]any{"InstanceID": "i-2", "PretaxAmount": "0.5"},
				},
			}}), nil
		}
		if r.Form.Get("NextToken") != "p2" {
			t.Fatalf("missing NextToken on page 2")
		}
		return jsonResponse(map[string]any{"Data": map[string]any{
			"Items": map[string]any{"Item": []any{map[string]any{"InstanceId": "i-2", "PretaxAmount": "1.0"}}},
		}}), nil
	}))
	costs, err := client.GetInstanceBills(context.Background(), Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}, "2026-12")
	if err != nil {
		t.Fatalf("bills: %v", err)
	}
	if costs.ByItem["i-1"] != 3.75 || costs.ByItem["i-2"] != 1.5 || costs.Total != 5.25 || costs.Currency != "CNY" {
		t.Fatalf("unexpected bills: %#v", costs)
	}
}

func TestCDTBillAggregatesOnlyCDTRows(t *testing.T) {
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		if r.Form.Get("Action") != "QueryAccountBill" || r.Form.Get("IsGroupByProduct") != "true" {
			t.Fatalf("unexpected request: %v", r.Form)
		}
		return jsonResponse(map[string]any{"Data": map[string]any{
			"Items": []any{
				map[string]any{"ProductCode": "ecs", "ProductName": "云服务器 ECS", "PretaxAmount": "100"},
				map[string]any{"ProductCode": "cdt_DataTransfer_public_cn", "ProductName": "云数据传输", "PretaxAmount": "12.345"},
				map[string]any{"ProductName": "Cloud Data Transfer", "PretaxAmount": 0.5},
			},
		}}), nil
	}))
	costs, err := client.GetCDTBill(context.Background(), Credentials{AccessKeyID: "AK", AccessKeySecret: "SK", SiteType: domain.SiteChina}, "2026-12")
	if err != nil {
		t.Fatalf("cdt bill: %v", err)
	}
	if costs.Total != 12.85 {
		t.Fatalf("expected 12.85, got %v (%#v)", costs.Total, costs)
	}
}

func TestControlInstanceStopMode(t *testing.T) {
	var gotAction, gotMode string
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		gotAction = r.Form.Get("Action")
		gotMode = r.Form.Get("StoppedMode")
		return jsonResponse(map[string]any{"RequestId": "ok"}), nil
	}))
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}
	if err := client.ControlInstance(context.Background(), cred, "cn-hangzhou", "i-1", "stop", domain.StopModeCharging); err != nil {
		t.Fatalf("stop keep charging: %v", err)
	}
	if gotAction != "StopInstance" || gotMode != domain.StopModeCharging {
		t.Fatalf("expected StopInstance KeepCharging, got %s %s", gotAction, gotMode)
	}
	if err := client.ControlInstance(context.Background(), cred, "cn-hangzhou", "i-1", "stop", domain.StopModeStopCharging); err != nil {
		t.Fatalf("stop stop charging: %v", err)
	}
	if gotMode != domain.StopModeStopCharging {
		t.Fatalf("expected StopCharging, got %s", gotMode)
	}
	if err := client.ControlInstance(context.Background(), cred, "cn-hangzhou", "i-1", "start", ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	if gotAction != "StartInstance" || gotMode != "" {
		t.Fatalf("expected StartInstance without mode, got %s %q", gotAction, gotMode)
	}
}
