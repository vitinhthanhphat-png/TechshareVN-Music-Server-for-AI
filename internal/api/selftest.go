package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/radio"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
)

const (
	r1Timeout         = 10 * time.Second
	r1TimeoutMS       = 10000
	r1WarnThresholdMS = 7000
	r1MaxBodyBytes    = 512 * 1024
	r1StreamTimeout   = 15 * time.Second
	r1ProxyTimeout    = 12 * time.Second
	r1OverallTimeout  = 45 * time.Second
	r1StreamMaxRead   = 16 * 1024
	r1StreamEarlyStop = 2048
	r1ProxyMaxRead    = 8 * 1024
	r1ProxyEarlyStop  = 1024
	r1DefaultQuery    = "nhạc trẻ"
)

type selfTestRequest struct {
	Target       string `json:"target"`
	KeyID        string `json:"key_id"`
	Query        string `json:"query"`
	IncludeProxy *bool  `json:"include_proxy"`
}

type selfTestStep struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Endpoint   string `json:"endpoint"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status"`
	DurationMS int64  `json:"duration_ms"`
	TTFBMS     int64  `json:"ttfb_ms"`
	BytesRead  int    `json:"bytes_read"`
	Detail     string `json:"detail"`
	Hint       string `json:"hint"`
}

type selfTestReport struct {
	OK          bool           `json:"ok"`
	Overall     string         `json:"overall"`
	TargetLabel string         `json:"target_label"`
	TestedURL   string         `json:"tested_url"`
	Query       string         `json:"query"`
	VideoID     string         `json:"video_id"`
	VideoTitle  string         `json:"video_title"`
	R1TimeoutMS int            `json:"r1_timeout_ms"`
	TotalMS     int64          `json:"total_ms"`
	Summary     string         `json:"summary"`
	Steps       []selfTestStep `json:"steps"`
}

func (s *Server) handleAdminDevicesSelfTest(w http.ResponseWriter, r *http.Request) {
	if !s.selfTestRunning.CompareAndSwap(false, true) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Một phiên kiểm thử Loa R1 đang chạy, vui lòng đợi hoàn tất",
		})
		return
	}
	defer s.selfTestRunning.Store(false)

	var req selfTestRequest
	if err := decodeJSONBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}

	target := strings.ToLower(strings.TrimSpace(req.Target))
	if target == "" {
		target = "lan"
	}
	query := strings.TrimSpace(req.Query)
	if query == "" {
		query = r1DefaultQuery
	}
	includeProxy := true
	if req.IncludeProxy != nil {
		includeProxy = *req.IncludeProxy
	}

	cfg := s.store.Get()
	lanURL, _ := resolveBaseURLs(r, cfg, s.port)

	var prefix, targetLabel, displayURL string
	switch target {
	case "lan":
		prefix = ""
		targetLabel = "URL LAN mặc định"
		displayURL = lanURL
	case "global_key":
		prefix = "/k/" + cfg.BridgeKey
		targetLabel = "Khóa chung (Bridge Key)"
		displayURL = lanURL + prefix
	case "device_key":
		dk, ok := s.devMgr.GetKey(strings.TrimSpace(req.KeyID))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "không tìm thấy khóa thiết bị"})
			return
		}
		prefix = "/k/" + dk.Key
		targetLabel = "Khóa thiết bị: " + dk.Name
		displayURL = lanURL + prefix
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "target không hợp lệ"})
		return
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "không thể khởi tạo cổng kiểm thử nội bộ: " + err.Error(),
		})
		return
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		_ = srv.Close()
		_ = ln.Close()
	}()

	transport := &http.Transport{
		DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
	}

	overallCtx, overallCancel := context.WithTimeout(r.Context(), r1OverallTimeout)
	defer overallCancel()

	baseURL := "http://" + ln.Addr().String() + prefix
	reportStart := time.Now()

	steps := make([]selfTestStep, 0, 5)

	// 1. Health check
	healthStep := s.probeR1Health(overallCtx, client, baseURL)
	if target == "lan" && cfg.RequireDeviceApproval && healthStep.Status == "pass" {
		healthStep.Detail += " · Chế độ duyệt IP đang bật (Self-Test giả lập loa LAN đã duyệt)"
	}
	steps = append(steps, healthStep)

	// 2. Search (n=1, R1 User-Agent, identity encoding, 512 KB cap)
	searchStep, videoID, videoTitle := s.probeR1Search(overallCtx, client, baseURL, query)
	steps = append(steps, searchStep)

	// 3. Related (n=20)
	var relatedStep selfTestStep
	if videoID == "" {
		relatedStep = selfTestStep{
			ID:       "related",
			Name:     "Gợi ý bài kế tiếp (/related)",
			Endpoint: "/related?n=20&id=...",
			Status:   "skip",
			Detail:   "Bỏ qua vì bước tìm kiếm không trả về video ID hợp lệ",
		}
	} else {
		relatedStep = s.probeR1Related(overallCtx, client, baseURL, videoID)
	}
	steps = append(steps, relatedStep)

	// 4. Stream MP3
	var streamStep selfTestStep
	if videoID == "" {
		streamStep = selfTestStep{
			ID:       "stream_mp3",
			Name:     "Phát nhạc MP3 (/stream.mp3)",
			Endpoint: "/stream.mp3?id=...",
			Status:   "skip",
			Detail:   "Bỏ qua vì bước tìm kiếm không trả về video ID hợp lệ",
		}
	} else {
		streamStep = s.probeR1StreamMP3(overallCtx, client, baseURL, videoID)
	}
	steps = append(steps, streamStep)

	// 5. Proxy MP3 (Radio VOV)
	hasPriorFail := false
	for _, st := range steps {
		if st.Status == "fail" {
			hasPriorFail = true
			break
		}
	}
	var proxyStep selfTestStep
	if !includeProxy {
		proxyStep = selfTestStep{
			ID:       "proxy_mp3",
			Name:     "Proxy Radio (/proxy.mp3)",
			Endpoint: "/proxy.mp3?url=...",
			Status:   "skip",
			Detail:   "Đã bỏ qua theo tùy chọn",
		}
	} else {
		proxyStep = s.probeR1ProxyMP3(overallCtx, client, baseURL, hasPriorFail)
	}
	steps = append(steps, proxyStep)

	failCount, warnCount, passCount := 0, 0, 0
	for _, st := range steps {
		switch st.Status {
		case "fail":
			failCount++
		case "warn":
			warnCount++
		case "pass":
			passCount++
		}
	}

	overall := "pass"
	if failCount > 0 {
		overall = "fail"
	} else if warnCount > 0 {
		overall = "warn"
	}

	var summary string
	switch overall {
	case "pass":
		summary = fmt.Sprintf("Tương thích hoàn toàn với Loa R1 (%d/%d bước đạt chuẩn).", passCount, len(steps))
	case "warn":
		summary = fmt.Sprintf("Tương thích có cảnh báo (%d đạt, %d cảnh báo) — nên xem chi tiết từng bước.", passCount, warnCount)
	default:
		summary = fmt.Sprintf("Phát hiện lỗi tương thích Loa R1 (%d lỗi, %d cảnh báo, %d đạt).", failCount, warnCount, passCount)
	}

	report := selfTestReport{
		OK:          overall != "fail",
		Overall:     overall,
		TargetLabel: targetLabel,
		TestedURL:   displayURL,
		Query:       query,
		VideoID:     videoID,
		VideoTitle:  videoTitle,
		R1TimeoutMS: r1TimeoutMS,
		TotalMS:     time.Since(reportStart).Milliseconds(),
		Summary:     summary,
		Steps:       steps,
	}

	s.log.Info("R1 self-test [%s]: %s (%dms, fail=%d, warn=%d, pass=%d)",
		targetLabel, overall, report.TotalMS, failCount, warnCount, passCount)

	writeJSON(w, http.StatusOK, report)
}

func (s *Server) newR1Request(ctx context.Context, fullURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "R1/1.0")
	req.Header.Set("Accept-Encoding", "identity")
	if s.selfTestToken != "" {
		req.Header.Set("X-Internal-SelfTest", s.selfTestToken)
	}
	return req, nil
}

func (s *Server) probeR1Health(parentCtx context.Context, client *http.Client, baseURL string) selfTestStep {
	step := selfTestStep{
		ID:       "health",
		Name:     "Kết nối & Trạng thái (/health)",
		Endpoint: "/health",
	}
	ctx, cancel := context.WithTimeout(parentCtx, r1Timeout)
	defer cancel()

	start := time.Now()
	req, err := s.newR1Request(ctx, baseURL+"/health")
	if err != nil {
		step.Status = "fail"
		step.DurationMS = time.Since(start).Milliseconds()
		step.Detail = "Không thể tạo request: " + err.Error()
		return step
	}
	resp, err := client.Do(req)
	step.DurationMS = time.Since(start).Milliseconds()
	if err != nil {
		step.Status = "fail"
		step.Detail = "Lỗi kết nối hoặc hết thời gian chờ 10s: " + err.Error()
		step.Hint = "Kiểm tra máy chủ HTTP nội bộ hoặc giảm tải hệ thống."
		return step
	}
	defer resp.Body.Close()

	step.HTTPStatus = resp.StatusCode
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, r1MaxBodyBytes+1))
	step.DurationMS = time.Since(start).Milliseconds()
	step.BytesRead = len(body)
	if readErr != nil {
		step.Status = "fail"
		step.Detail = "Không đọc được phản hồi: " + readErr.Error()
		return step
	}
	if resp.StatusCode == http.StatusForbidden {
		errMsg := parseJSONError(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Bị từ chối truy cập (HTTP 403): %s", errMsg)
		step.Hint = classifyR1ForbiddenHint(errMsg)
		return step
	}
	if resp.StatusCode != http.StatusOK {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, parseJSONError(body))
		return step
	}

	var payload struct {
		OK           bool   `json:"ok"`
		Deno         bool   `json:"deno"`
		PotOK        bool   `json:"pot_ok"`
		YtDlpVersion string `json:"ytdlp_version"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		step.Status = "fail"
		step.Detail = "Phản hồi JSON không hợp lệ: " + err.Error()
		return step
	}
	if !payload.OK {
		step.Status = "fail"
		step.Detail = "Server trả về ok=false"
		return step
	}

	verText := payload.YtDlpVersion
	if verText == "" {
		verText = "chưa rõ"
	}
	if !payload.Deno || !payload.PotOK {
		missing := make([]string, 0, 2)
		if !payload.Deno {
			missing = append(missing, "Deno")
		}
		if !payload.PotOK {
			missing = append(missing, "PO-Token")
		}
		step.Status = "warn"
		step.Detail = fmt.Sprintf("Server phản hồi tốt (yt-dlp %s) nhưng thiếu %s", verText, strings.Join(missing, " & "))
		step.Hint = "YouTube có thể chặn hoặc trả về link lỗi nếu thiếu Deno / PO-Token. Kiểm tra mục Cập nhật."
		return step
	}
	step.Status = "pass"
	step.Detail = fmt.Sprintf("OK (yt-dlp %s, Deno & PO-Token sẵn sàng)", verText)
	return step
}

func (s *Server) probeR1Search(parentCtx context.Context, client *http.Client, baseURL, query string) (selfTestStep, string, string) {
	ep := "/search?n=1&q=" + url.QueryEscape(query)
	step := selfTestStep{
		ID:       "search",
		Name:     "Tìm bài hát (/search)",
		Endpoint: ep,
	}
	ctx, cancel := context.WithTimeout(parentCtx, r1Timeout)
	defer cancel()

	start := time.Now()
	req, err := s.newR1Request(ctx, baseURL+ep)
	if err != nil {
		step.Status = "fail"
		step.DurationMS = time.Since(start).Milliseconds()
		step.Detail = "Không thể tạo request: " + err.Error()
		return step, "", ""
	}
	resp, err := client.Do(req)
	if err != nil {
		step.DurationMS = time.Since(start).Milliseconds()
		step.Status = "fail"
		step.Detail = "Lỗi hoặc quá thời gian chờ 10s của Loa R1: " + err.Error()
		step.Hint = "Loa R1 hủy kết nối nếu /search mất quá 10 giây. Kiểm tra worker yt-dlp và đường truyền Internet."
		return step, "", ""
	}
	defer resp.Body.Close()

	step.HTTPStatus = resp.StatusCode
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, r1MaxBodyBytes+1))
	step.DurationMS = time.Since(start).Milliseconds()
	step.BytesRead = len(body)
	if readErr != nil {
		step.Status = "fail"
		step.Detail = "Lỗi đọc dữ liệu: " + readErr.Error()
		return step, "", ""
	}
	if resp.StatusCode == http.StatusForbidden {
		errMsg := parseJSONError(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Bị từ chối truy cập (HTTP 403): %s", errMsg)
		step.Hint = classifyR1ForbiddenHint(errMsg)
		return step, "", ""
	}
	if len(body) > r1MaxBodyBytes {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Phản hồi vượt giới hạn 512 KB của Loa R1 (%d bytes)", len(body))
		step.Hint = "Loa R1 chỉ nhận tối đa 512 KB mỗi phản hồi HTTP JSON."
		return step, "", ""
	}
	if resp.StatusCode != http.StatusOK {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, parseJSONError(body))
		return step, "", ""
	}

	var items []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(body, &items); err != nil {
		step.Status = "fail"
		step.Detail = "Phản hồi JSON không phải mảng hợp lệ: " + err.Error()
		return step, "", ""
	}
	if len(items) == 0 {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Không tìm thấy kết quả nào cho %q", query)
		step.Hint = "Thử từ khóa khác hoặc kiểm tra cookies.txt / cập nhật yt-dlp."
		return step, "", ""
	}
	vid := strings.TrimSpace(items[0].ID)
	title := strings.TrimSpace(items[0].Title)
	if !security.ValidYouTubeID(vid) || title == "" {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Kết quả đầu tiên thiếu ID 11 ký tự hoặc tiêu đề (id=%q)", vid)
		return step, "", ""
	}

	if step.DurationMS >= r1WarnThresholdMS {
		step.Status = "warn"
		step.Detail = fmt.Sprintf("Tìm thấy %q (%s) nhưng phản hồi chậm: %dms", title, vid, step.DurationMS)
		step.Hint = "Gần ngưỡng timeout 10.000ms của Loa R1; kiểm tra mạng hoặc CPU server."
	} else {
		step.Status = "pass"
		step.Detail = fmt.Sprintf("Tìm thấy %q (%s) trong %dms", title, vid, step.DurationMS)
	}
	return step, vid, title
}

func (s *Server) probeR1Related(parentCtx context.Context, client *http.Client, baseURL, videoID string) selfTestStep {
	ep := "/related?n=20&id=" + url.QueryEscape(videoID)
	step := selfTestStep{
		ID:       "related",
		Name:     "Gợi ý bài kế tiếp (/related)",
		Endpoint: ep,
	}
	ctx, cancel := context.WithTimeout(parentCtx, r1Timeout)
	defer cancel()

	start := time.Now()
	req, err := s.newR1Request(ctx, baseURL+ep)
	if err != nil {
		step.Status = "fail"
		step.DurationMS = time.Since(start).Milliseconds()
		step.Detail = "Không thể tạo request: " + err.Error()
		return step
	}
	resp, err := client.Do(req)
	if err != nil {
		step.DurationMS = time.Since(start).Milliseconds()
		step.Status = "fail"
		step.Detail = "Lỗi hoặc quá thời gian chờ 10s của Loa R1: " + err.Error()
		step.Hint = "Tính năng tự động phát bài tiếp theo trên Loa R1 có thể bị lỗi."
		return step
	}
	defer resp.Body.Close()

	step.HTTPStatus = resp.StatusCode
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, r1MaxBodyBytes+1))
	step.DurationMS = time.Since(start).Milliseconds()
	step.BytesRead = len(body)
	if readErr != nil {
		step.Status = "fail"
		step.Detail = "Lỗi đọc dữ liệu: " + readErr.Error()
		return step
	}
	if resp.StatusCode == http.StatusForbidden {
		errMsg := parseJSONError(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Bị từ chối truy cập (HTTP 403): %s", errMsg)
		step.Hint = classifyR1ForbiddenHint(errMsg)
		return step
	}
	if len(body) > r1MaxBodyBytes {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Phản hồi vượt giới hạn 512 KB của Loa R1 (%d bytes)", len(body))
		return step
	}
	if resp.StatusCode != http.StatusOK {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, parseJSONError(body))
		return step
	}

	var items []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &items); err != nil {
		step.Status = "fail"
		step.Detail = "Phản hồi JSON không hợp lệ: " + err.Error()
		return step
	}
	validCount := 0
	for _, it := range items {
		if security.ValidYouTubeID(strings.TrimSpace(it.ID)) {
			validCount++
		}
	}
	if validCount == 0 {
		step.Status = "warn"
		step.Detail = "Không có bài gợi ý hợp lệ trả về"
		step.Hint = "Loa R1 vẫn phát được bài đầu, nhưng tự động chuyển bài liên quan có thể không chạy."
		return step
	}
	if step.DurationMS >= r1WarnThresholdMS {
		step.Status = "warn"
		step.Detail = fmt.Sprintf("Trả về %d bài gợi ý nhưng mất %dms", validCount, step.DurationMS)
		step.Hint = "Gần ngưỡng timeout 10.000ms của Loa R1."
		return step
	}
	step.Status = "pass"
	step.Detail = fmt.Sprintf("Trả về %d bài gợi ý hợp lệ trong %dms", validCount, step.DurationMS)
	return step
}

func (s *Server) probeR1StreamMP3(parentCtx context.Context, client *http.Client, baseURL, videoID string) selfTestStep {
	ep := "/stream.mp3?id=" + url.QueryEscape(videoID)
	step := selfTestStep{
		ID:       "stream_mp3",
		Name:     "Phát nhạc MP3 (/stream.mp3)",
		Endpoint: ep,
	}
	ctx, cancel := context.WithTimeout(parentCtx, r1StreamTimeout)
	defer cancel()

	start := time.Now()
	req, err := s.newR1Request(ctx, baseURL+ep)
	if err != nil {
		step.Status = "fail"
		step.DurationMS = time.Since(start).Milliseconds()
		step.Detail = "Không thể tạo request: " + err.Error()
		return step
	}
	resp, err := client.Do(req)
	if err != nil {
		step.DurationMS = time.Since(start).Milliseconds()
		step.Status = "fail"
		step.Detail = "Lỗi mở luồng MP3: " + err.Error()
		step.Hint = "Kiểm tra ffmpeg, cookies.txt hoặc PO-Token trên máy chủ."
		return step
	}
	defer resp.Body.Close()

	step.HTTPStatus = resp.StatusCode
	if resp.StatusCode == http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errMsg := parseJSONError(body)
		step.DurationMS = time.Since(start).Milliseconds()
		step.BytesRead = len(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Bị từ chối truy cập (HTTP 403): %s", errMsg)
		step.Hint = classifyR1ForbiddenHint(errMsg)
		return step
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		step.DurationMS = time.Since(start).Milliseconds()
		step.BytesRead = len(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, parseJSONError(body))
		step.Hint = "Kiểm tra YouTube cookies.txt, Deno, PO-Token hoặc nhật ký máy chủ."
		return step
	}

	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	buf, ttfbMS, readErr := readStreamSample(resp.Body, start, r1StreamMaxRead, r1StreamEarlyStop)
	step.TTFBMS = ttfbMS
	step.DurationMS = time.Since(start).Milliseconds()
	step.BytesRead = len(buf)

	if len(buf) == 0 {
		step.Status = "fail"
		if readErr != nil {
			step.Detail = "Không nhận được byte âm thanh nào: " + readErr.Error()
		} else {
			step.Detail = "Luồng MP3 trả về rỗng (0 bytes)"
		}
		step.Hint = "Có thể YouTube chặn IP hoặc ffmpeg gặp lỗi giải mã."
		return step
	}
	if !strings.Contains(ctype, "audio/mpeg") {
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Sai Content-Type: %q (cần audio/mpeg)", resp.Header.Get("Content-Type"))
		return step
	}
	if !looksLikeMP3(buf) {
		step.Status = "fail"
		step.Detail = "Dữ liệu đầu luồng không phải khung MP3 hợp lệ (thiếu ID3/frame sync)"
		return step
	}
	if ttfbMS >= r1TimeoutMS {
		step.Status = "warn"
		step.Detail = fmt.Sprintf("MP3 hợp lệ (%d bytes) nhưng TTFB %dms vượt ngưỡng 10s của Loa R1", len(buf), ttfbMS)
		step.Hint = "Loa R1 có thể bị timeout trước khi nhận byte âm thanh đầu tiên."
		return step
	}
	if ttfbMS >= r1WarnThresholdMS {
		step.Status = "warn"
		step.Detail = fmt.Sprintf("MP3 hợp lệ (%d bytes) nhưng TTFB hơi chậm: %dms", len(buf), ttfbMS)
		step.Hint = "Gần ngưỡng timeout 10.000ms của Loa R1."
		return step
	}
	step.Status = "pass"
	step.Detail = fmt.Sprintf("MP3 hợp lệ (audio/mpeg, TTFB %dms, đã đọc %d bytes)", ttfbMS, len(buf))
	return step
}

func (s *Server) probeR1ProxyMP3(parentCtx context.Context, client *http.Client, baseURL string, hasPriorFail bool) selfTestStep {
	testURL := radio.DefaultProxyTestURL()
	ep := "/proxy.mp3?url=" + url.QueryEscape(testURL)
	step := selfTestStep{
		ID:       "proxy_mp3",
		Name:     "Proxy Radio (/proxy.mp3)",
		Endpoint: "/proxy.mp3?url=" + testURL,
	}
	ctx, cancel := context.WithTimeout(parentCtx, r1ProxyTimeout)
	defer cancel()

	start := time.Now()
	req, err := s.newR1Request(ctx, baseURL+ep)
	if err != nil {
		step.Status = "fail"
		step.DurationMS = time.Since(start).Milliseconds()
		step.Detail = "Không thể tạo request: " + err.Error()
		return step
	}
	resp, err := client.Do(req)
	if err != nil {
		step.DurationMS = time.Since(start).Milliseconds()
		if !hasPriorFail {
			step.Status = "warn"
			step.Detail = "Không đọc được luồng mẫu VOV qua /proxy.mp3: " + err.Error()
			step.Hint = "Máy chủ đặt ngoài Việt Nam có thể bị đài VOV chặn, trong khi /proxy.mp3 vẫn hoạt động bình thường với nguồn khác."
		} else {
			step.Status = "fail"
			step.Detail = "Lỗi mở /proxy.mp3: " + err.Error()
		}
		return step
	}
	defer resp.Body.Close()

	step.HTTPStatus = resp.StatusCode
	if resp.StatusCode == http.StatusForbidden {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		errMsg := parseJSONError(body)
		step.DurationMS = time.Since(start).Milliseconds()
		step.BytesRead = len(body)
		step.Status = "fail"
		step.Detail = fmt.Sprintf("Bị từ chối truy cập (HTTP 403): %s", errMsg)
		step.Hint = classifyR1ForbiddenHint(errMsg)
		return step
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		step.DurationMS = time.Since(start).Milliseconds()
		step.BytesRead = len(body)
		if !hasPriorFail {
			step.Status = "warn"
			step.Detail = fmt.Sprintf("Đài VOV mẫu trả về HTTP %d (%s)", resp.StatusCode, parseJSONError(body))
			step.Hint = "Đài VOV có thể chặn IP ngoài Việt Nam hoặc tạm gián đoạn; các bước cốt lõi khác vẫn hoạt động tốt."
		} else {
			step.Status = "fail"
			step.Detail = fmt.Sprintf("HTTP %d: %s", resp.StatusCode, parseJSONError(body))
		}
		return step
	}

	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	buf, ttfbMS, readErr := readStreamSample(resp.Body, start, r1ProxyMaxRead, r1ProxyEarlyStop)
	step.TTFBMS = ttfbMS
	step.DurationMS = time.Since(start).Milliseconds()
	step.BytesRead = len(buf)

	if len(buf) == 0 || !strings.Contains(ctype, "audio/mpeg") || !looksLikeMP3(buf) {
		detail := "Dữ liệu luồng Radio mẫu không hợp lệ"
		if len(buf) == 0 {
			if readErr != nil {
				detail = "Luồng VOV mẫu không trả về dữ liệu: " + readErr.Error()
			} else {
				detail = "Luồng VOV mẫu trả về rỗng (0 bytes)"
			}
		} else if !strings.Contains(ctype, "audio/mpeg") {
			detail = fmt.Sprintf("Sai Content-Type: %q (cần audio/mpeg)", resp.Header.Get("Content-Type"))
		}
		if !hasPriorFail {
			step.Status = "warn"
			step.Detail = detail
			step.Hint = "Đài VOV có thể chặn IP ngoài Việt Nam hoặc tạm ngưng; /proxy.mp3 vẫn có thể hoạt động với link radio khác."
		} else {
			step.Status = "fail"
			step.Detail = detail
		}
		return step
	}
	if ttfbMS >= r1WarnThresholdMS {
		step.Status = "warn"
		step.Detail = fmt.Sprintf("Proxy Radio MP3 hợp lệ (%d bytes) nhưng TTFB chậm: %dms", len(buf), ttfbMS)
		step.Hint = "Gần ngưỡng timeout 10.000ms của Loa R1."
		return step
	}
	step.Status = "pass"
	step.Detail = fmt.Sprintf("Proxy Radio MP3 hợp lệ (TTFB %dms, đã đọc %d bytes)", ttfbMS, len(buf))
	return step
}

func readStreamSample(r io.Reader, start time.Time, maxBytes, earlyStop int) ([]byte, int64, error) {
	buf := make([]byte, 0, maxBytes)
	tmp := make([]byte, 2048)
	var ttfbMS int64
	for len(buf) < maxBytes {
		remain := maxBytes - len(buf)
		if remain > len(tmp) {
			remain = len(tmp)
		}
		n, err := r.Read(tmp[:remain])
		if n > 0 {
			if ttfbMS == 0 {
				ttfbMS = time.Since(start).Milliseconds()
				if ttfbMS <= 0 {
					ttfbMS = 1
				}
			}
			buf = append(buf, tmp[:n]...)
			if len(buf) >= earlyStop {
				return buf, ttfbMS, nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, ttfbMS, nil
			}
			return buf, ttfbMS, err
		}
	}
	return buf, ttfbMS, nil
}

func parseJSONError(body []byte) string {
	var obj struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &obj); err == nil && strings.TrimSpace(obj.Error) != "" {
		return strings.TrimSpace(obj.Error)
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 160 {
		s = s[:160]
	}
	if s == "" {
		return "không có chi tiết lỗi"
	}
	return s
}

func classifyR1ForbiddenHint(errMsg string) string {
	switch strings.ToLower(strings.TrimSpace(errMsg)) {
	case "forbidden":
		return "Server đang bật yêu cầu khóa trên mạng LAN hoặc khóa /k/<key> không đúng. Hãy kiểm tra cài đặt bảo mật hoặc chọn đúng Khóa chung / Khóa thiết bị."
	case "device pending approval":
		return "Chế độ duyệt thiết bị (Approval Mode) đang bật và URL LAN chưa được duyệt. Hãy duyệt thiết bị trong tab Thiết bị hoặc dùng URL có khóa /k/<key>."
	case "device disabled":
		return "Khóa thiết bị này đang bị tắt (Disabled). Hãy bật lại khóa trong tab Thiết bị trước khi cấu hình cho Loa R1."
	case "device blocked":
		return "Địa chỉ IP này đang bị chặn trong danh sách Thiết bị. Hãy gỡ chặn trước khi thử lại."
	default:
		return "Kiểm tra lại quyền truy cập LAN, chế độ duyệt thiết bị hoặc trạng thái khóa /k/<key>."
	}
}

func looksLikeMP3(b []byte) bool {
	if len(b) >= 3 && b[0] == 'I' && b[1] == 'D' && b[2] == '3' {
		return true
	}
	limit := len(b) - 1
	if limit > 512 {
		limit = 512
	}
	for i := 0; i < limit; i++ {
		if b[i] == 0xFF && (b[i+1]&0xE0) == 0xE0 && (b[i+1]&0x18) != 0x08 && (b[i+1]&0x06) != 0x00 {
			return true
		}
	}
	return false
}
