package aliyun

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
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

func TestValidRegion(t *testing.T) {
	valid := []string{"cn-hangzhou", "cn-hongkong", "ap-southeast-1", "us-east-1", "me-east-1", "cn-shanghai-finance-1"}
	for _, region := range valid {
		if !ValidRegion(region) {
			t.Fatalf("expected %q to be valid", region)
		}
	}
	invalid := []string{"", "a", "cn-", "CN-HANGZHOU", "cn-hangzhou.evil.com/x", "cn_hangzhou", "cn hangzhou", "https://evil", strings.Repeat("a", 33), "-cn"}
	for _, region := range invalid {
		if ValidRegion(region) {
			t.Fatalf("expected %q to be rejected", region)
		}
	}
}

func TestInvalidRegionRejectedBeforeNetworkCall(t *testing.T) {
	called := false
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		called = true
		return jsonResponse(map[string]any{}), nil
	}))
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}
	for _, region := range []string{"cn-hangzhou.evil.com/x", "evil.com#", "cn hangzhou", "cn-"} {
		if _, err := client.DiscoverInstances(context.Background(), cred, region); err == nil {
			t.Fatalf("DiscoverInstances accepted invalid region %q", region)
		}
		if _, err := client.GetInstances(context.Background(), cred, region, []string{"i-1"}); err == nil {
			t.Fatalf("GetInstances accepted invalid region %q", region)
		}
		if err := client.ControlInstance(context.Background(), cred, region, "i-1", "start", ""); err == nil {
			t.Fatalf("ControlInstance accepted invalid region %q", region)
		}
	}
	if called {
		t.Fatal("invalid region must be rejected before any HTTP request is sent")
	}
	if err := client.ControlInstance(context.Background(), cred, "cn-hangzhou", "i 1", "start", ""); err == nil {
		t.Fatal("ControlInstance must reject instance IDs with whitespace")
	}
}

func TestPaginatedRequestsFailInsteadOfTruncating(t *testing.T) {
	ctx := context.Background()
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}

	describeCalls := 0
	describeClient := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		describeCalls++
		return jsonResponse(map[string]any{
			"Instances": map[string]any{"Instance": []any{}},
			"NextToken": "token-" + strconv.Itoa(describeCalls),
		}), nil
	}))
	if _, err := describeClient.DiscoverInstances(ctx, cred, "cn-hangzhou"); err == nil || !strings.Contains(err.Error(), "pagination exceeded") {
		t.Fatalf("expected pagination limit error, got %v", err)
	}
	if describeCalls != 50 {
		t.Fatalf("expected 50 DescribeInstances calls, got %d", describeCalls)
	}

	billCalls := 0
	billClient := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		billCalls++
		return jsonResponse(map[string]any{"Data": map[string]any{
			"Items":     []any{},
			"NextToken": "bill-" + strconv.Itoa(billCalls),
		}}), nil
	}))
	if _, err := billClient.GetInstanceBills(ctx, cred, "2026-12"); err == nil || !strings.Contains(err.Error(), "pagination exceeded") {
		t.Fatalf("expected instance bill pagination limit error, got %v", err)
	}
	if billCalls != 100 {
		t.Fatalf("expected 100 DescribeInstanceBill calls, got %d", billCalls)
	}
}

func TestGetBalanceValidatesResponse(t *testing.T) {
	ctx := context.Background()
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}
	cases := []struct {
		name    string
		body    any
		wantErr bool
		want    float64
	}{
		{"missing data", map[string]any{"RequestId": "1"}, true, 0},
		{"missing amount", map[string]any{"Data": map[string]any{"Currency": "CNY"}}, true, 0},
		{"null amount", map[string]any{"Data": map[string]any{"AvailableAmount": nil}}, true, 0},
		{"non numeric amount", map[string]any{"Data": map[string]any{"AvailableAmount": "not-a-number"}}, true, 0},
		{"non finite amount", map[string]any{"Data": map[string]any{"AvailableAmount": "NaN"}}, true, 0},
		{"valid string amount", map[string]any{"Data": map[string]any{"AvailableAmount": "12.34", "Currency": "CNY"}}, false, 12.34},
		{"valid numeric amount", map[string]any{"Data": map[string]any{"AvailableAmount": float64(0), "Currency": "USD"}}, false, 0},
	}
	for _, tc := range cases {
		client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(tc.body), nil
		}))
		balance, err := client.GetBalance(ctx, cred)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%s: expected error, got %#v", tc.name, balance)
			}
			continue
		}
		if err != nil || balance.Amount != tc.want {
			t.Fatalf("%s: balance=%#v err=%v", tc.name, balance, err)
		}
	}
}

func TestGetTrafficRejectsInvalidScope(t *testing.T) {
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatal("invalid scope must be rejected before any HTTP request")
		return nil, nil
	}))
	if _, err := client.GetTraffic(context.Background(), Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}, "bogus"); err == nil {
		t.Fatal("expected invalid scope error")
	}
}

func TestTrafficCacheSeparatesSites(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		one := float64(1024 * 1024 * 1024)
		return jsonResponse(map[string]any{"TrafficDetails": []any{
			map[string]any{"BusinessRegionId": "cn-hangzhou", "Traffic": one},
		}}), nil
	}))
	china := Credentials{SiteType: domain.SiteChina, AccessKeyID: "SAME-AK", AccessKeySecret: "SK"}
	intl := Credentials{SiteType: domain.SiteInternational, AccessKeyID: "SAME-AK", AccessKeySecret: "SK"}
	for i := 0; i < 2; i++ {
		if _, err := client.GetTraffic(context.Background(), china, domain.ScopeChina); err != nil {
			t.Fatalf("china traffic: %v", err)
		}
	}
	if _, err := client.GetTraffic(context.Background(), intl, domain.ScopeChina); err != nil {
		t.Fatalf("international traffic: %v", err)
	}
	if calls != 2 {
		t.Fatalf("same AccessKey ID on different sites must not share cache, calls=%d", calls)
	}
}

func TestGetTrafficAllowsExplicitEmptyTrafficDetails(t *testing.T) {
	cred := Credentials{SiteType: domain.SiteChina, AccessKeyID: "EMPTY-AK", AccessKeySecret: "SK"}
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"top level empty list", map[string]any{"RequestId": "r1", "TrafficDetails": []any{}}},
		{"nested Data empty list", map[string]any{"RequestId": "r2", "Data": map[string]any{"TrafficDetails": []any{}}}},
		{"nested Item empty list", map[string]any{"RequestId": "r3", "TrafficDetails": map[string]any{"Item": []any{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				return jsonResponse(tc.body), nil
			}))
			res, err := client.GetTraffic(context.Background(), cred, domain.ScopeChina)
			if err != nil {
				t.Fatalf("explicit empty TrafficDetails must be valid zero traffic, got err=%v", err)
			}
			if res.UsedGB != 0 || res.ByRegion == nil || len(res.ByRegion) != 0 {
				t.Fatalf("unexpected zero traffic result: %#v", res)
			}
			if res.FetchedAt.IsZero() || calls != 1 {
				t.Fatalf("expected one successful fetch with timestamp, calls=%d res=%#v", calls, res)
			}
		})
	}

	// A response with the field entirely missing is still malformed and must fail.
	missingClient := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
		return jsonResponse(map[string]any{"RequestId": "missing"}), nil
	}))
	if _, err := missingClient.GetTraffic(context.Background(), Credentials{AccessKeyID: "MISSING-AK", AccessKeySecret: "SK"}, domain.ScopeChina); err == nil {
		t.Fatal("missing TrafficDetails field must still return an error")
	}
}

func TestControlInstanceVerifiesStatusAfterAmbiguousFailure(t *testing.T) {
	cred := Credentials{AccessKeyID: "AK", AccessKeySecret: "SK"}

	for _, tc := range []struct {
		name       string
		action     string
		cloudState string
		wantNil    bool
	}{
		{"start timed out but instance Starting", "start", "Starting", true},
		{"start failed and instance already Running", "start", "Running", true},
		{"start failed and instance still Stopped", "start", "Stopped", false},
		{"stop timed out but instance Stopping", "stop", "Stopping", true},
		{"stop timed out and instance Stopped", "stop", "Stopped", true},
		{"stop failed and instance still Running", "stop", "Running", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			describeCalls := 0
			client := newTestClient(rtFunc(func(r *http.Request) (*http.Response, error) {
				_ = r.ParseForm()
				switch r.Form.Get("Action") {
				case "StartInstance", "StopInstance":
					resp := jsonResponse(map[string]any{"Code": "IncorrectInstanceStatus", "Message": "status conflict"})
					resp.StatusCode = 400
					return resp, nil
				case "DescribeInstances":
					describeCalls++
					return jsonResponse(map[string]any{"Instances": map[string]any{"Instance": []any{
						map[string]any{"InstanceId": "i-1", "Status": tc.cloudState},
					}}}), nil
				default:
					t.Fatalf("unexpected action %q", r.Form.Get("Action"))
					return nil, nil
				}
			}))

			err := client.ControlInstance(context.Background(), cred, "cn-hangzhou", "i-1", tc.action, domain.StopModeCharging)
			if tc.wantNil && err != nil {
				t.Fatalf("expected nil after cloud status verification, got %v", err)
			}
			if !tc.wantNil && err == nil {
				t.Fatal("expected original error when cloud status does not show transition")
			}
			if describeCalls != 1 {
				t.Fatalf("expected exactly 1 DescribeInstances verification call, got %d", describeCalls)
			}
		})
	}
}
