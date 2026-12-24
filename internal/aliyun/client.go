package aliyun

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"cdtguard/internal/domain"
)

// Provider is the cloud capability boundary used by the engine. Tests supply a fake implementation.
type Provider interface {
	DiscoverInstances(ctx context.Context, cred Credentials, region string) ([]InstanceInfo, error)
	GetInstances(ctx context.Context, cred Credentials, region string, instanceIDs []string) ([]InstanceInfo, error)
	GetTraffic(ctx context.Context, cred Credentials, scope string) (TrafficResult, error)
	ControlInstance(ctx context.Context, cred Credentials, region, instanceID, action, stopMode string) error
	GetBalance(ctx context.Context, cred Credentials) (BillingBalance, error)
	GetInstanceBills(ctx context.Context, cred Credentials, cycle string) (BillingCosts, error)
	GetCDTBill(ctx context.Context, cred Credentials, cycle string) (BillingCosts, error)
}

type Credentials struct {
	SiteType        string
	AccessKeyID     string
	AccessKeySecret string
}

func (c Credentials) normalized() Credentials {
	c.SiteType = normalizeSite(c.SiteType)
	c.AccessKeyID = strings.TrimSpace(c.AccessKeyID)
	c.AccessKeySecret = strings.TrimSpace(c.AccessKeySecret)
	return c
}

type TrafficResult struct {
	UsedGB    float64
	ByRegion  map[string]float64
	FetchedAt time.Time
}

type InstanceInfo struct {
	RegionID           string
	InstanceID         string
	Name               string
	InstanceType       string
	Status             string
	PublicIP           string
	PublicIPv6         string
	ChargeType         string
	InternetChargeType string
	NetworkType        string
	CDTEligible        bool
	EligibilityReason  string
}

type BillingBalance struct {
	Amount   float64
	Currency string
}

type BillingCosts struct {
	Total    float64
	ByItem   map[string]float64
	Currency string
}

type Client struct {
	httpClient *http.Client

	trafficMu sync.Mutex
	traffic   map[string]trafficCacheEntry
}

type trafficCacheEntry struct {
	byRegion  map[string]float64
	createdAt time.Time
}

func NewClient() *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 18 * time.Second},
		traffic:    make(map[string]trafficCacheEntry),
	}
}

// WithHTTPClient replaces the underlying HTTP client. Used by tests.
func (c *Client) WithHTTPClient(hc *http.Client) *Client {
	c.httpClient = hc
	return c
}

func normalizeSite(site string) string {
	if strings.EqualFold(strings.TrimSpace(site), domain.SiteInternational) {
		return domain.SiteInternational
	}
	return domain.SiteChina
}

// TrafficClass maps an ECS region ID to the CDT billing pool it belongs to.
func TrafficClass(region string) string {
	trimmed := strings.TrimSpace(region)
	if strings.HasPrefix(trimmed, "cn-") && trimmed != "cn-hongkong" {
		return domain.ScopeChina
	}
	return domain.ScopeInternational
}

// ValidRegion reports whether region looks like an Aliyun region ID
// (for example cn-hangzhou or ap-southeast-1). Region IDs are embedded in the
// ECS API host name, so untrusted input must never contain URL separators.
func ValidRegion(region string) bool {
	region = strings.TrimSpace(region)
	if len(region) < 2 || len(region) > 32 {
		return false
	}
	if region[0] < 'a' || region[0] > 'z' {
		return false
	}
	if region[len(region)-1] == '-' {
		return false
	}
	for i := 0; i < len(region); i++ {
		c := region[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

func validRegion(region string) bool { return ValidRegion(region) }

func sameCDTBillingMonth(a, b time.Time) bool {
	ta, tb := a.In(domain.BillingZone), b.In(domain.BillingZone)
	return ta.Year() == tb.Year() && ta.Month() == tb.Month()
}

// BillingMonth returns the natural billing month in Asia/Shanghai.
func BillingMonth(at time.Time) string {
	return at.In(domain.BillingZone).Format("2006-01")
}

func (c *Client) GetTraffic(ctx context.Context, cred Credentials, scope string) (TrafficResult, error) {
	cred = cred.normalized()
	if cred.AccessKeyID == "" || cred.AccessKeySecret == "" {
		return TrafficResult{}, errors.New("access key is not configured")
	}
	if scope != domain.ScopeChina && scope != domain.ScopeInternational {
		return TrafficResult{}, errors.New("invalid traffic scope")
	}
	byRegion, fetchedAt, err := c.getAllTraffic(ctx, cred)
	if err != nil {
		return TrafficResult{}, err
	}
	result := TrafficResult{ByRegion: map[string]float64{}, FetchedAt: fetchedAt}
	for region, gb := range byRegion {
		if TrafficClass(region) != scope {
			continue
		}
		result.ByRegion[region] = roundGB(gb)
		result.UsedGB += gb
	}
	result.UsedGB = roundGB(result.UsedGB)
	return result, nil
}

func roundGB(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func (c *Client) getAllTraffic(ctx context.Context, cred Credentials) (map[string]float64, time.Time, error) {
	// Include the site type in the cache key: the same AccessKey ID string can
	// exist independently on the China and International sites.
	key := cred.SiteType + ":" + cred.AccessKeyID
	now := time.Now()
	c.trafficMu.Lock()
	if cached, ok := c.traffic[key]; ok &&
		now.Sub(cached.createdAt) < 45*time.Second &&
		sameCDTBillingMonth(cached.createdAt, now) {
		c.trafficMu.Unlock()
		return cloneMap(cached.byRegion), cached.createdAt.UTC(), nil
	}
	c.trafficMu.Unlock()

	for attempt := 0; attempt < 2; attempt++ {
		reqStartedAt := time.Now()
		result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, "cn-hongkong", "cdt.aliyuncs.com", "2021-08-13", "ListCdtInternetTraffic", nil)
		if err != nil {
			return nil, time.Time{}, err
		}
		byRegion, err := trafficByRegion(result)
		if err != nil {
			return nil, time.Time{}, err
		}
		if !sameCDTBillingMonth(reqStartedAt, time.Now()) {
			if attempt == 0 {
				continue
			}
			return nil, time.Time{}, errors.New("CDT traffic query straddled billing month boundary")
		}
		c.trafficMu.Lock()
		prev, ok := c.traffic[key]
		if !ok || !sameCDTBillingMonth(prev.createdAt, reqStartedAt) || !reqStartedAt.Before(prev.createdAt) {
			c.traffic[key] = trafficCacheEntry{byRegion: cloneMap(byRegion), createdAt: reqStartedAt}
		}
		c.trafficMu.Unlock()
		return byRegion, reqStartedAt.UTC(), nil
	}
	return nil, time.Time{}, errors.New("CDT traffic query straddled billing month boundary")
}

func cloneMap(src map[string]float64) map[string]float64 {
	dst := make(map[string]float64, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// trafficDetailsItems returns the TrafficDetails array and whether the field was
// present as a list. An explicitly empty list ([]) is valid and means zero CDT
// traffic so far this month; a missing or non-list field is a malformed response.
func trafficDetailsItems(result map[string]any) ([]any, bool) {
	if items := asSlice(result["TrafficDetails"]); items != nil {
		return items, true
	}
	if data, ok := result["Data"].(map[string]any); ok {
		if items := asSlice(data["TrafficDetails"]); items != nil {
			return items, true
		}
	}
	return nil, false
}

func trafficByRegion(result map[string]any) (map[string]float64, error) {
	items, ok := trafficDetailsItems(result)
	if !ok {
		return nil, errors.New("CDT response has no TrafficDetails")
	}
	byRegion := make(map[string]float64)
	for _, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		region := stringValue(obj["BusinessRegionId"])
		if region == "" {
			region = "unknown"
		}
		bytesVal, err := finiteTrafficNumber(obj["Traffic"])
		if err != nil {
			return nil, err
		}
		gb := bytesVal / (1024 * 1024 * 1024)
		byRegion[region] += gb
		if math.IsInf(byRegion[region], 0) || math.IsNaN(byRegion[region]) {
			return nil, errors.New("CDT traffic sum overflow")
		}
	}
	return byRegion, nil
}

// DiscoverInstances lists every ECS instance in one region.
func (c *Client) DiscoverInstances(ctx context.Context, cred Credentials, region string) ([]InstanceInfo, error) {
	cred = cred.normalized()
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, errors.New("region_id is required")
	}
	if !validRegion(region) {
		return nil, errors.New("invalid region_id")
	}
	var all []InstanceInfo
	seenTokens := map[string]bool{}
	nextToken := ""
	for page := 0; page < 50; page++ {
		params := map[string]string{"RegionId": region, "MaxResults": "100"}
		if nextToken != "" {
			params["NextToken"] = nextToken
		}
		result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, region, "ecs."+region+".aliyuncs.com", "2014-05-26", "DescribeInstances", params)
		if err != nil {
			return nil, err
		}
		all = append(all, parseInstances(result, region)...)
		token := stringValue(result["NextToken"])
		if token == "" {
			nextToken = ""
			break
		}
		if token == nextToken || seenTokens[token] {
			return nil, errors.New("aliyun DescribeInstances repeated NextToken")
		}
		seenTokens[token] = true
		nextToken = token
	}
	if nextToken != "" {
		return nil, errors.New("aliyun DescribeInstances pagination exceeded safety limit")
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].InstanceID < all[j].InstanceID })
	return all, nil
}

// GetInstances fetches details for specific instance IDs (or all in the region when empty).
func (c *Client) GetInstances(ctx context.Context, cred Credentials, region string, instanceIDs []string) ([]InstanceInfo, error) {
	cred = cred.normalized()
	region = strings.TrimSpace(region)
	if region == "" {
		return nil, errors.New("region_id is required")
	}
	if !validRegion(region) {
		return nil, errors.New("invalid region_id")
	}
	if len(instanceIDs) == 0 {
		return c.DiscoverInstances(ctx, cred, region)
	}
	const chunkSize = 100
	var all []InstanceInfo
	for start := 0; start < len(instanceIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(instanceIDs) {
			end = len(instanceIDs)
		}
		chunk := instanceIDs[start:end]
		seenTokens := map[string]bool{}
		nextToken := ""
		for page := 0; page < 10; page++ {
			params := map[string]string{
				"RegionId":    region,
				"InstanceIds": mustJSON(chunk),
				"MaxResults":  "100",
			}
			if nextToken != "" {
				params["NextToken"] = nextToken
			}
			result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, region, "ecs."+region+".aliyuncs.com", "2014-05-26", "DescribeInstances", params)
			if err != nil {
				return nil, err
			}
			all = append(all, parseInstances(result, region)...)
			token := stringValue(result["NextToken"])
			if token == "" {
				nextToken = ""
				break
			}
			if token == nextToken || seenTokens[token] {
				return nil, errors.New("aliyun DescribeInstances repeated NextToken")
			}
			seenTokens[token] = true
			nextToken = token
		}
		if nextToken != "" {
			return nil, errors.New("aliyun DescribeInstances pagination exceeded safety limit")
		}
	}
	return all, nil
}

func mustJSON(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func parseInstances(result map[string]any, region string) []InstanceInfo {
	rawItems := nestedSlice(result, "Instances", "Instance")
	if len(rawItems) == 0 {
		if container, ok := result["Instances"].(map[string]any); ok {
			if single, ok := container["Instance"].(map[string]any); ok {
				rawItems = []any{single}
			}
		}
	}
	items := make([]InstanceInfo, 0, len(rawItems))
	for _, raw := range rawItems {
		obj, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		info := InstanceInfo{
			RegionID:           region,
			InstanceID:         stringValue(obj["InstanceId"]),
			Name:               stringValue(obj["InstanceName"]),
			InstanceType:       stringValue(obj["InstanceType"]),
			Status:             normalizeStatus(stringValue(obj["Status"])),
			ChargeType:         stringValue(obj["InstanceChargeType"]),
			InternetChargeType: stringValue(obj["InternetChargeType"]),
			NetworkType:        strings.ToLower(stringValue(firstNonNil(obj["InstanceNetworkType"], obj["NetworkType"]))),
		}
		if info.InstanceID == "" {
			continue
		}
		if info.Name == "" {
			info.Name = info.InstanceID
		}
		info.PublicIP = firstAddress(obj["EipAddress"])
		if info.PublicIP == "" {
			info.PublicIP = firstAddress(obj["PublicIpAddress"])
		}
		info.PublicIPv6 = firstAddress(obj["Ipv6Address"])
		if info.PublicIPv6 == "" {
			info.PublicIPv6 = firstAddress(obj["Ipv6Addresses"])
		}
		if info.PublicIPv6 == "" {
			info.PublicIPv6 = firstIPv6FromInterfaces(obj)
		}
		if info.NetworkType == "" {
			if _, hasVPC := obj["VpcAttributes"]; hasVPC {
				info.NetworkType = "vpc"
			}
		}
		info.CDTEligible, info.EligibilityReason = EvaluateEligibility(info)
		items = append(items, info)
	}
	return items
}

func firstNonNil(values ...any) any {
	for _, value := range values {
		if value != nil {
			if s, ok := value.(string); ok && strings.TrimSpace(s) == "" {
				continue
			}
			return value
		}
	}
	return nil
}

func normalizeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running":
		return domain.StatusRunning
	case "stopped":
		return domain.StatusStopped
	case "starting":
		return domain.StatusStarting
	case "stopping":
		return domain.StatusStopping
	default:
		return domain.StatusUnknown
	}
}

// EvaluateEligibility determines whether an ECS instance can consume CDT internet traffic.
func EvaluateEligibility(info InstanceInfo) (bool, string) {
	if strings.EqualFold(info.NetworkType, "classic") {
		return false, "经典网络实例不支持 CDT 计费"
	}
	switch {
	case strings.EqualFold(info.InternetChargeType, "PayByBandwidth"):
		return false, "固定带宽计费实例不消耗 CDT 公网流量"
	case strings.EqualFold(info.InternetChargeType, "PayByTraffic"):
		return true, "按流量计费，适用 CDT"
	case info.PublicIP != "":
		return true, "检测到公网 IP/EIP，实际计费方式以阿里云控制台为准"
	default:
		return false, "未检测到按流量计费的公网 IP/EIP"
	}
}

func (c *Client) ControlInstance(ctx context.Context, cred Credentials, region, instanceID, action, stopMode string) error {
	cred = cred.normalized()
	region = strings.TrimSpace(region)
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" || region == "" {
		return errors.New("region_id and instance_id are required")
	}
	if !validRegion(region) {
		return errors.New("invalid region_id")
	}
	if len(instanceID) > 128 || strings.ContainsAny(instanceID, " \t\r\n") {
		return errors.New("invalid instance_id")
	}
	params := map[string]string{"RegionId": region, "InstanceId": instanceID}
	actionLower := strings.ToLower(action)
	apiAction := "StartInstance"
	switch actionLower {
	case "start":
		apiAction = "StartInstance"
	case "stop":
		apiAction = "StopInstance"
		if stopMode != domain.StopModeStopCharging {
			stopMode = domain.StopModeCharging
		}
		params["StoppedMode"] = stopMode
	default:
		return errors.New("action must be start or stop")
	}
	_, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, region, "ecs."+region+".aliyuncs.com", "2014-05-26", apiAction, params)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// StartInstance/StopInstance are state transitions, not idempotent reads: the
	// first request may have reached Aliyun even though its response timed out,
	// after which retries fail with status-conflict errors. Verify actual ECS
	// status once before reporting failure and triggering false alerts/backoff.
	vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	infos, vErr := c.GetInstances(vctx, cred, region, []string{instanceID})
	if vErr != nil {
		return err
	}
	for _, info := range infos {
		if info.InstanceID != instanceID {
			continue
		}
		if actionLower == "start" && (info.Status == domain.StatusStarting || info.Status == domain.StatusRunning) {
			return nil
		}
		if actionLower == "stop" && (info.Status == domain.StatusStopping || info.Status == domain.StatusStopped) {
			return nil
		}
	}
	return err
}

// ---------- BSS billing ----------

type bssEndpoint struct {
	region   string
	host     string
	currency string
}

func bssForSite(site string) bssEndpoint {
	if normalizeSite(site) == domain.SiteInternational {
		return bssEndpoint{region: "ap-southeast-1", host: "business.ap-southeast-1.aliyuncs.com", currency: "USD"}
	}
	return bssEndpoint{region: "cn-hangzhou", host: "business.aliyuncs.com", currency: "CNY"}
}

func (c *Client) GetBalance(ctx context.Context, cred Credentials) (BillingBalance, error) {
	cred = cred.normalized()
	bss := bssForSite(cred.SiteType)
	result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, bss.region, bss.host, "2017-12-14", "QueryAccountBalance", nil)
	if err != nil {
		return BillingBalance{}, err
	}
	data, ok := result["Data"].(map[string]any)
	if !ok {
		return BillingBalance{}, errors.New("aliyun QueryAccountBalance response missing Data")
	}
	rawAmount, ok := data["AvailableAmount"]
	if !ok || rawAmount == nil {
		return BillingBalance{}, errors.New("aliyun QueryAccountBalance response missing AvailableAmount")
	}
	amount, err := moneyNumber(rawAmount)
	if err != nil {
		return BillingBalance{}, fmt.Errorf("aliyun QueryAccountBalance invalid AvailableAmount: %w", err)
	}
	balance := BillingBalance{
		Amount:   amount,
		Currency: stringValue(data["Currency"]),
	}
	if balance.Currency == "" {
		balance.Currency = stringValue(result["Currency"])
	}
	if balance.Currency == "" {
		balance.Currency = bss.currency
	}
	return balance, nil
}

// moneyNumber parses a monetary JSON field and rejects malformed or non-finite values.
func moneyNumber(value any) (float64, error) {
	var parsed float64
	switch typed := value.(type) {
	case float64:
		parsed = typed
	case json.Number:
		v, err := typed.Float64()
		if err != nil {
			return 0, err
		}
		parsed = v
	case string:
		v, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, err
		}
		parsed = v
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	default:
		return 0, fmt.Errorf("unsupported numeric value %v", value)
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, errors.New("non-finite amount")
	}
	return parsed, nil
}

// GetInstanceBills fetches the whole account's instance bill for one month in a
// single paginated query and aggregates PretaxAmount by InstanceID.
func (c *Client) GetInstanceBills(ctx context.Context, cred Credentials, cycle string) (BillingCosts, error) {
	cred = cred.normalized()
	bss := bssForSite(cred.SiteType)
	out := BillingCosts{ByItem: map[string]float64{}, Currency: bss.currency}
	seenTokens := map[string]bool{}
	nextToken := ""
	for page := 0; page < 100; page++ {
		params := map[string]string{
			"BillingCycle": cycle,
			"Granularity":  "MONTHLY",
			"MaxResults":   "300",
		}
		if nextToken != "" {
			params["NextToken"] = nextToken
		}
		result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, bss.region, bss.host, "2017-12-14", "DescribeInstanceBill", params)
		if err != nil {
			return BillingCosts{}, err
		}
		data, _ := result["Data"].(map[string]any)
		items := asSlice(data["Items"])
		if len(items) == 0 {
			items = asSlice(result["Items"])
		}
		for _, raw := range items {
			obj, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			cloudID := stringValue(firstNonNil(obj["InstanceID"], obj["InstanceId"], obj["ResourceId"]))
			if cloudID == "" {
				continue
			}
			out.ByItem[cloudID] += number(obj["PretaxAmount"])
			if cur := stringValue(obj["Currency"]); cur != "" {
				out.Currency = cur
			}
		}
		token := stringValue(firstNonNil(data["NextToken"], result["NextToken"]))
		if token == "" {
			nextToken = ""
			break
		}
		if seenTokens[token] || token == nextToken {
			return BillingCosts{}, errors.New("aliyun DescribeInstanceBill repeated NextToken")
		}
		seenTokens[token] = true
		nextToken = token
	}
	if nextToken != "" {
		return BillingCosts{}, errors.New("aliyun DescribeInstanceBill pagination exceeded safety limit")
	}
	for _, value := range out.ByItem {
		out.Total += value
	}
	out.Total = roundMoney(out.Total)
	for key, value := range out.ByItem {
		out.ByItem[key] = roundMoney(value)
	}
	return out, nil
}

// GetCDTBill aggregates the CDT product rows from QueryAccountBill grouped by product.
func (c *Client) GetCDTBill(ctx context.Context, cred Credentials, cycle string) (BillingCosts, error) {
	cred = cred.normalized()
	bss := bssForSite(cred.SiteType)
	out := BillingCosts{ByItem: map[string]float64{}, Currency: bss.currency}
	seenTokens := map[string]bool{}
	nextToken := ""
	for page := 0; page < 50; page++ {
		params := map[string]string{
			"BillingCycle":     cycle,
			"IsGroupByProduct": "true",
			"MaxResults":       "300",
		}
		if nextToken != "" {
			params["NextToken"] = nextToken
		}
		result, err := c.call(ctx, cred.AccessKeyID, cred.AccessKeySecret, bss.region, bss.host, "2017-12-14", "QueryAccountBill", params)
		if err != nil {
			return BillingCosts{}, err
		}
		data, _ := result["Data"].(map[string]any)
		items := asSlice(data["Items"])
		if len(items) == 0 {
			items = asSlice(result["Items"])
		}
		for _, raw := range items {
			obj, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			productCode := strings.ToLower(stringValue(obj["ProductCode"]))
			productName := strings.ToLower(stringValue(obj["ProductName"]))
			if !strings.Contains(productCode, "cdt") &&
				!strings.Contains(productName, "云数据传输") &&
				!strings.Contains(productName, "cloud data transfer") {
				continue
			}
			out.ByItem["cdt"] += number(obj["PretaxAmount"])
			out.Total += number(obj["PretaxAmount"])
			if cur := stringValue(obj["Currency"]); cur != "" {
				out.Currency = cur
			}
		}
		token := stringValue(firstNonNil(data["NextToken"], result["NextToken"]))
		if token == "" {
			nextToken = ""
			break
		}
		if seenTokens[token] || token == nextToken {
			return BillingCosts{}, errors.New("aliyun QueryAccountBill repeated NextToken")
		}
		seenTokens[token] = true
		nextToken = token
	}
	if nextToken != "" {
		return BillingCosts{}, errors.New("aliyun QueryAccountBill pagination exceeded safety limit")
	}
	out.Total = roundMoney(out.Total)
	return out, nil
}

func roundMoney(v float64) float64 {
	return math.Round(v*100) / 100
}

// ---------- RPC plumbing ----------

func (c *Client) call(ctx context.Context, accessKeyID, secret, region, host, version, action string, extras map[string]string) (map[string]any, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		result, retry, err := c.callOnce(ctx, accessKeyID, secret, region, host, version, action, extras)
		if err == nil {
			return result, nil
		}
		last = err
		if !retry || attempt == 2 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(1<<attempt)*300*time.Millisecond + time.Duration(attempt*100)*time.Millisecond):
		}
	}
	return nil, last
}

func (c *Client) callOnce(ctx context.Context, accessKeyID, secret, region, host, version, action string, extras map[string]string) (map[string]any, bool, error) {
	// Defense in depth: every request must target an *.aliyuncs.com endpoint and
	// never follow a user-controlled region into another host.
	if !strings.HasSuffix(host, ".aliyuncs.com") || strings.ContainsAny(host, "/\\?#@ \t\r\n") {
		return nil, false, fmt.Errorf("invalid aliyun endpoint host %q", host)
	}
	params := map[string]string{
		"AccessKeyId":      accessKeyID,
		"Action":           action,
		"Format":           "JSON",
		"RegionId":         region,
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureNonce":   randomNonce(),
		"SignatureVersion": "1.0",
		"Timestamp":        time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"Version":          version,
	}
	for key, value := range extras {
		params[key] = value
	}
	params["Signature"] = sign(params, secret)
	form := url.Values{}
	for key, value := range params {
		form.Set(key, value)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, true, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode >= 500, err
	}
	var result map[string]any
	if err = json.Unmarshal(body, &result); err != nil {
		return nil, resp.StatusCode >= 500, fmt.Errorf("aliyun %s invalid response: %w", action, err)
	}
	if resp.StatusCode >= 400 {
		message := compactMessage(result, body)
		return nil, resp.StatusCode >= 500 || resp.StatusCode == 429 || isRetryableTimestampError(stringValue(result["Code"]), message),
			fmt.Errorf("aliyun %s http %d: %s", action, resp.StatusCode, message)
	}
	if code := stringValue(result["Code"]); code != "" && !isSuccessCode(code) {
		message := stringValue(result["Message"])
		return nil, strings.Contains(strings.ToLower(code), "throttl") || isRetryableTimestampError(code, message),
			fmt.Errorf("aliyun %s %s: %s", action, code, message)
	}
	if action == "ListCdtInternetTraffic" && !hasTrafficDetails(result) {
		return nil, true, errors.New("CDT response has no TrafficDetails")
	}
	return result, false, nil
}

func isSuccessCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "ok", "200", "success":
		return true
	default:
		return false
	}
}

func compactMessage(result map[string]any, raw []byte) string {
	message := stringValue(result["Message"])
	if message == "" {
		message = string(raw)
	}
	if runes := []rune(message); len(runes) > 500 {
		message = string(runes[:500]) + "…"
	}
	return message
}

func isRetryableTimestampError(code, message string) bool {
	text := strings.ToLower(strings.ReplaceAll(code+" "+message, " ", ""))
	return strings.Contains(text, "timestamp") &&
		(strings.Contains(text, "expired") || strings.Contains(text, "notsupplied") || strings.Contains(text, "missing"))
}

func sign(values map[string]string, secret string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		if key != "Signature" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	var canonical strings.Builder
	for index, key := range keys {
		if index > 0 {
			canonical.WriteByte('&')
		}
		canonical.WriteString(percentEncode(key))
		canonical.WriteByte('=')
		canonical.WriteString(percentEncode(values[key]))
	}
	stringToSign := "POST&%2F&" + percentEncode(canonical.String())
	hash := hmac.New(sha1.New, []byte(secret+"&"))
	_, _ = hash.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(hash.Sum(nil))
}

func percentEncode(value string) string {
	encoded := url.QueryEscape(value)
	encoded = strings.ReplaceAll(encoded, "+", "%20")
	encoded = strings.ReplaceAll(encoded, "*", "%2A")
	return strings.ReplaceAll(encoded, "%7E", "~")
}

func randomNonce() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	return hex.EncodeToString(raw)
}

// ---------- JSON helpers ----------

func hasTrafficDetails(result map[string]any) bool {
	_, ok := trafficDetailsItems(result)
	return ok
}

func nestedSlice(value map[string]any, parents ...string) []any {
	var current any = value
	for _, parent := range parents {
		obj, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = obj[parent]
	}
	return asSlice(current)
}

func asSlice(value any) []any {
	if values, ok := value.([]any); ok {
		return values
	}
	if obj, ok := value.(map[string]any); ok {
		if values, ok := obj["Item"].([]any); ok {
			return values
		}
		if item, ok := obj["Item"].(map[string]any); ok {
			return []any{item}
		}
	}
	return nil
}

func firstAddress(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case []any:
		for _, item := range typed {
			if address := firstAddress(item); address != "" {
				return address
			}
		}
	case map[string]any:
		for _, key := range []string{"IpAddress", "Ipv6Address", "Address"} {
			if address := firstAddress(typed[key]); address != "" {
				return address
			}
		}
	}
	return ""
}

func firstIPv6FromInterfaces(instance map[string]any) string {
	paths := [][]string{{"NetworkInterface"}, {"NetworkInterfaces", "NetworkInterface"}}
	var interfaces []any
	for _, path := range paths {
		interfaces = append(interfaces, nestedSlice(instance, path...)...)
	}
	for _, item := range interfaces {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		addresses := nestedSlice(obj, "Ipv6Sets", "Ipv6Set")
		if address := firstAddress(addresses); address != "" {
			return address
		}
	}
	return ""
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		if typed == math.Trunc(typed) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	default:
		return ""
	}
}

func number(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case json.Number:
		parsed, _ := typed.Float64()
		return parsed
	case string:
		parsed, _ := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return 0
		}
		return parsed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	default:
		return 0
	}
}

func finiteTrafficNumber(value any) (float64, error) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 {
			return 0, fmt.Errorf("invalid CDT traffic value %v", typed)
		}
		return typed, nil
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
			return 0, fmt.Errorf("invalid CDT traffic value %q", typed.String())
		}
		return parsed, nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
			return 0, fmt.Errorf("invalid CDT traffic value %q", typed)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("invalid CDT traffic value %v", value)
	}
}
