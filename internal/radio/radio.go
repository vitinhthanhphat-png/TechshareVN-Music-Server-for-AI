package radio

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/config"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/loghub"
	"github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI/internal/security"
)

// Station matches the /radio API response item.
type Station struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Source string `json:"source"`
	Logo   string `json:"logo"`
}

var vovStations = []Station{
	{Name: "VOV1 - Thời sự", URL: "https://str.vov.gov.vn/vovlive/vov1vov5Vietnamese.sdp_aac/playlist.m3u8", Source: "VOV"},
	{Name: "VOV2 - Văn hoá Xã hội", URL: "http://audio-lss.vov.vn/live/vov2.m3u8", Source: "VOV"},
	{Name: "VOV3 - Âm nhạc", URL: "http://audio-lss.vov.vn/live/vov3.m3u8", Source: "VOV"},
	{Name: "VOV4 - Dân tộc", URL: "http://audio-lss.vov.vn/live/vov4.m3u8", Source: "VOV"},
	{Name: "VOV5 - Đối ngoại", URL: "http://audio-lss.vov.vn/live/vov5.m3u8", Source: "VOV"},
	{Name: "VOV Giao thông Hà Nội", URL: "http://play.vovgiaothong.vn/live/gthn/playlist.m3u8", Source: "VOV"},
	{Name: "VOV Giao thông TP.HCM", URL: "http://play.vovgiaothong.vn/live/gthcm/playlist.m3u8", Source: "VOV"},
}

// DefaultProxyTestURL returns the built-in radio stream URL used by the Loa R1 proxy self-test.
func DefaultProxyTestURL() string {
	if len(vovStations) > 0 && vovStations[0].URL != "" {
		return vovStations[0].URL
	}
	return "http://audio-lss.vov.vn/live/vov2.m3u8"
}

type radioBrowserItem struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	URLResolved string `json:"url_resolved"`
	CountryCode string `json:"countrycode"`
	Favicon     string `json:"favicon"`
}

// Service returns built-in VOV stations, user custom radios, and Radio Browser API results.
type Service struct {
	store  *config.Store
	log    *loghub.Hub
	client *http.Client
}

// NewService creates a radio Service.
func NewService(store *config.Store, log *loghub.Hub) *Service {
	return &Service{
		store:  store,
		log:    log,
		client: security.NewSafeHTTPClient(8 * time.Second),
	}
}

// Search aggregates VOV stations, custom radios, and Radio Browser results.
func (s *Service) Search(ctx context.Context, q string) []Station {
	qTrim := strings.TrimSpace(q)
	qLower := strings.ToLower(qTrim)

	out := make([]Station, 0, len(vovStations)+40)
	for _, st := range vovStations {
		if qLower == "" || strings.Contains(strings.ToLower(st.Name), qLower) {
			out = append(out, st)
		}
	}

	if s.store != nil {
		for _, cr := range s.store.Get().CustomRadios {
			if strings.TrimSpace(cr.URL) == "" {
				continue
			}
			src := cr.Source
			if src == "" {
				src = "Custom"
			}
			if qLower == "" || strings.Contains(strings.ToLower(cr.Name), qLower) || strings.Contains(strings.ToLower(src), qLower) {
				out = append(out, Station{
					Name:   cr.Name,
					URL:    cr.URL,
					Source: src,
					Logo:   "",
				})
			}
		}
	}

	params := url.Values{}
	params.Set("limit", "40")
	params.Set("hidebroken", "true")
	params.Set("order", "clickcount")
	params.Set("reverse", "true")
	if qTrim != "" {
		params.Set("name", qTrim)
	} else {
		params.Set("countrycode", "VN")
	}

	apiURL := "https://de1.api.radio-browser.info/json/stations/search?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return out
	}
	req.Header.Set("User-Agent", "TechshareVN-MusicServer/1.0")

	resp, err := s.client.Do(req)
	if err != nil {
		if s.log != nil {
			s.log.Warn("radio-browser error: %v", err)
		}
		return out
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return out
	}

	var items []radioBrowserItem
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		if s.log != nil {
			s.log.Warn("radio-browser decode error: %v", err)
		}
		return out
	}

	for _, it := range items {
		streamURL := strings.TrimSpace(it.URLResolved)
		if streamURL == "" {
			streamURL = strings.TrimSpace(it.URL)
		}
		if streamURL == "" {
			continue
		}
		out = append(out, Station{
			Name:   strings.TrimSpace(it.Name),
			URL:    streamURL,
			Source: it.CountryCode,
			Logo:   it.Favicon,
		})
	}
	return out
}
