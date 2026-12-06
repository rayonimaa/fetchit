package modules

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

// ---------------------------------------------------------------------------
// Tidal URL Detection & Parsing
// ---------------------------------------------------------------------------

var tidalURLRe = regexp.MustCompile(
	`(?i)^(?:https?://)?(?:[a-z0-9\-]+\.)?tidal\.com/(?:[a-z]{2}/)?(?:browse/)?(?P<type>track|album|playlist|video|mix)/(?P<id>[a-zA-Z0-9_\-]+)`,
)

// isTidalURL returns true if the input URL matches Tidal web formats.
func isTidalURL(rawURL string) bool {
	return tidalURLRe.MatchString(rawURL)
}

type tidalURLInfo struct {
	Type string // "track", "album", "playlist", "video", "mix"
	ID   string
}

// parseTidalURL extracts resource type and ID from a Tidal URL.
func parseTidalURL(rawURL string) (*tidalURLInfo, error) {
	m := tidalURLRe.FindStringSubmatch(rawURL)
	if m == nil {
		return nil, fmt.Errorf("not a valid Tidal URL: %s", rawURL)
	}
	typeIdx := tidalURLRe.SubexpIndex("type")
	idIdx := tidalURLRe.SubexpIndex("id")
	return &tidalURLInfo{
		Type: strings.ToLower(m[typeIdx]),
		ID:   m[idIdx],
	}, nil
}

// ---------------------------------------------------------------------------
// Lucida Integration (Primary Proxy Engine)
// ---------------------------------------------------------------------------

var tidalCoverSizeRe = regexp.MustCompile(`(?i)/\d+x\d+\.(jpg|jpeg|png)$`)

func upgradeTidalLucidaCoverURL(rawURL string) string {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return ""
	}
	if strings.Contains(strings.ToLower(u), "resources.tidal.com/images/") {
		return tidalCoverSizeRe.ReplaceAllString(u, "/1280x1280.jpg")
	}
	return u
}

func fetchTidalCoverCached(cache *CoverCache, binDir, rawURL string, client *http.Client) []byte {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return nil
	}
	upgraded := upgradeTidalLucidaCoverURL(u)
	if upgraded != "" && upgraded != u {
		if data := cache.GetOrFetch(binDir, upgraded, client, nil); len(data) > 0 {
			return data
		}
	}
	return cache.GetOrFetch(binDir, u, client, nil)
}

// tryLucidaTidalDownload attempts downloading Tidal content via Lucida.
func tryLucidaTidalDownload(cfg *Config, binDir string, client *http.Client, tidalURL string) ([]string, error) {
	if err := checkLucidaAvailability(client, cfg); err != nil {
		return nil, fmt.Errorf("lucida check failed: %w", err)
	}

	pageData, err := resolveLucidaMetadata(client, cfg, tidalURL)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve metadata via Lucida: %w", err)
	}

	info := pageData.Info
	var tracksToDownload []LucidaTrack

	isPlaylistMode := false
	var albumOrPlaylistTitle string

	switch strings.ToLower(info.Type) {
	case "album":
		isPlaylistMode = true
		albumOrPlaylistTitle = info.Title
		tracksToDownload = info.Tracks
	case "playlist":
		isPlaylistMode = true
		albumOrPlaylistTitle = info.Title
		tracksToDownload = info.Tracks
	case "track":
		albumTitle := ""
		if info.Album != nil {
			albumTitle = info.Album.Title
		}
		albumOrPlaylistTitle = albumTitle
		tracksToDownload = []LucidaTrack{{
			Title:        info.Title,
			URL:          info.URL,
			Artists:      info.Artists,
			CoverArtwork: info.CoverArtwork,
			ReleaseDate:  info.ReleaseDate,
			TrackNumber:  info.TrackNumber,
			DiscNumber:   info.DiscNumber,
			Genre:        info.Genre,
			Album:        info.Album,
		}}
	default:
		if len(info.Tracks) > 0 {
			tracksToDownload = info.Tracks
			isPlaylistMode = len(info.Tracks) > 1
		} else {
			return nil, fmt.Errorf("unsupported or empty Lucida container: %s", info.Type)
		}
	}

	if len(tracksToDownload) == 0 {
		return nil, errors.New("no tracks found in Tidal item via Lucida")
	}

	var savedFiles []string
	var spinnerIdx int32
	coverCache := NewCoverCache()
	coverClient := &http.Client{Timeout: coverFetchTimeout}

	for i, trk := range tracksToDownload {
		trackNum := trk.TrackNumber
		if trackNum == 0 {
			trackNum = i + 1
		}

		var artistNames []string
		for _, a := range trk.Artists {
			if a.Name != "" {
				artistNames = append(artistNames, a.Name)
			}
		}
		artistStr := strings.Join(artistNames, ", ")

		namingOpts := cfg.NamingOpts
		if isPlaylistMode && !cfg.ExplicitNumbering {
			namingOpts.IncludeNumbering = true
		}

		meta := FileMeta{
			Title:       trk.Title,
			Artist:      artistStr,
			Album:       albumOrPlaylistTitle,
			TrackNumber: trackNum,
			Extension:   "flac",
		}
		baseName, namerErr := generateFilename(meta, namingOpts)
		if namerErr != nil {
			if cfg.Verbose {
				logWarn(fmt.Sprintf("custom namer: %v — failsafe filename applied: %s", namerErr, baseName))
			} else {
				logWarn(fmt.Sprintf("namer: no input, using failsafe %s", baseName))
			}
		}
		destPath := filepath.Join(cfg.OutputDir, baseName)

		logPhase(fmt.Sprintf("[%d/%d] Fetching (Lucida): %s", i+1, len(tracksToDownload), trk.Title))

		handoffResp, err := requestLucidaTrackHandoff(client, cfg, &trk, pageData.TokenExpiry)
		if err != nil {
			if len(tracksToDownload) == 1 || (i == 0 && len(tracksToDownload) > 1) {
				return nil, fmt.Errorf("track handoff failed: %w", err)
			}
			logWarn(fmt.Sprintf("handoff failed for '%s': %v", trk.Title, err))
			continue
		}

		if err := pollLucidaDownloadStatus(client, cfg, handoffResp.Server, handoffResp.Handoff); err != nil {
			if len(tracksToDownload) == 1 || (i == 0 && len(tracksToDownload) > 1) {
				return nil, fmt.Errorf("server processing failed: %w", err)
			}
			logWarn(fmt.Sprintf("processing error for '%s': %v", trk.Title, err))
			continue
		}

		// If the track has a direct URL from Lucida, prefer ChunkDownloader; otherwise stream.
		dlURL := fmt.Sprintf("https://%s.lucida.to/api/fetch/request/%s/download", handoffResp.Server, handoffResp.Handoff)
		dl := &ChunkDownloader{
			URL:         dlURL,
			Connections: cfg.Connections,
			Client:      NewChunkHTTPClient(cfg.Connections),
		}
		dlCtx := context.Background()
		dlErr := dl.Download(dlCtx, destPath, func(done, total int64) {
			if total > 0 && isTerminalStdout && !cfg.Verbose {
				pct := float64(done) / float64(total) * 100.0
				idx := atomic.AddInt32(&spinnerIdx, 1)
				drawProgressBar(int(idx), pct, "", "", "downloading TIDAL stream…")
			}
		})
		if dlErr != nil {
			// Fall back to streamLucidaAudio on ChunkDownloader failure.
			if streamErr := streamLucidaAudio(client, cfg, handoffResp.Server, handoffResp.Handoff, destPath, &spinnerIdx); streamErr != nil {
				if len(tracksToDownload) == 1 || (i == 0 && len(tracksToDownload) > 1) {
					return nil, fmt.Errorf("audio stream failed: %w", streamErr)
				}
				logWarn(fmt.Sprintf("streaming failed for '%s': %v", trk.Title, streamErr))
				continue
			}
		}

		// Transcode if mp3 requested BEFORE tagging/cover embed so ID3v2.3 & cover stay intact
		if strings.EqualFold(cfg.Format, "mp3") {
			if converted, tErr := transcodeAudio(binDir, destPath, "mp3"); tErr == nil {
				destPath = converted
			}
		}

		// Embed metadata tags and cached front cover art
		if !cfg.NoTags || !cfg.NoCover {
			tm, coverURL := extractLucidaTrackMeta(info, trk, i, len(tracksToDownload))
			var cover []byte
			if !cfg.NoCover && coverURL != "" {
				cover = fetchTidalCoverCached(coverCache, binDir, coverURL, coverClient)
			}
			_ = EmbedBasicMetadataWithOptions(destPath, tm, cover, MetadataOptions{
				BinDir:  binDir,
				NoTags:  cfg.NoTags,
				NoCover: cfg.NoCover,
			})
		}

		cleanupIntermediateFiles(destPath)
		logOK(fmt.Sprintf("Saved: %s", filepath.Base(destPath)))
		savedFiles = append(savedFiles, destPath)
	}

	if len(savedFiles) == 0 {
		return nil, fmt.Errorf("all tracks failed via Lucida proxy")
	}

	return savedFiles, nil
}

// ---------------------------------------------------------------------------
// Official Tidal API Client (Fallback Engine)
// ---------------------------------------------------------------------------

const (
	tidalClientID     = "fX2JxdmntZWK0ixT"
	tidalClientSecret = "1Nn9AfDAjxrgJFJbKNWLeAyKGVGmINuXPPLHVXAvxAg="
	tidalAuthBaseURL  = "https://auth.tidal.com/v1/oauth2"
	tidalAPIBaseURL   = "https://listen.tidal.com/v1"
)

type TidalSession struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	ExpiresAt    int64  `json:"expires_at"`
	UserID       int64  `json:"user_id,omitempty"`
}

type TidalDeviceAuthResponse struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	ExpiresIn               int64  `json:"expiresIn"`
	Interval                int    `json:"interval"`
}

type TidalTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	User         struct {
		UserID int64 `json:"userId"`
	} `json:"user"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	SubStatus        int    `json:"sub_status"`
}

type TidalArtist struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type TidalAlbumMeta struct {
	ID             int64         `json:"id"`
	Title          string        `json:"title"`
	Cover          string        `json:"cover"`
	ReleaseDate    string        `json:"releaseDate"`
	NumberOfTracks int           `json:"numberOfTracks"`
	Artists        []TidalArtist `json:"artists"`
}

type TidalTrackItem struct {
	ID           int64          `json:"id"`
	Title        string         `json:"title"`
	Duration     int            `json:"duration"`
	TrackNumber  int            `json:"trackNumber"`
	VolumeNumber int            `json:"volumeNumber"`
	Artist       TidalArtist    `json:"artist"`
	Artists      []TidalArtist  `json:"artists"`
	Album        TidalAlbumMeta `json:"album"`
}

type TidalAlbumResponse struct {
	ID             int64          `json:"id"`
	Title          string         `json:"title"`
	Cover          string         `json:"cover"`
	ReleaseDate    string         `json:"releaseDate"`
	NumberOfTracks int            `json:"numberOfTracks"`
	Artists        []TidalArtist  `json:"artists"`
	Items          TidalTrackList `json:"tracks"`
}

type TidalTrackList struct {
	Limit              int              `json:"limit"`
	Offset             int              `json:"offset"`
	TotalNumberOfItems int              `json:"totalNumberOfItems"`
	Items              []TidalTrackItem `json:"items"`
}

type TidalPlaylistItem struct {
	Item TidalTrackItem `json:"item"`
	Type string         `json:"type"`
}

type TidalPlaylistResponse struct {
	UUID        string `json:"uuid"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Image       string `json:"image"`
	SquareImage string `json:"squareImage"`
}

type TidalPlaylistItemsResponse struct {
	Limit              int                 `json:"limit"`
	Offset             int                 `json:"offset"`
	TotalNumberOfItems int                 `json:"totalNumberOfItems"`
	Items              []TidalPlaylistItem `json:"items"`
}

type TidalPlaybackInfo struct {
	TrackID           int64  `json:"trackId"`
	AssetPresentation string `json:"assetPresentation"`
	AudioMode         string `json:"audioMode"`
	AudioQuality      string `json:"audioQuality"`
	ManifestMimeType  string `json:"manifestMimeType"`
	Manifest          string `json:"manifest"` // Base64 encoded
}

type TidalBTSManifest struct {
	MimeType       string   `json:"mimeType"`
	Codecs         string   `json:"codecs"`
	EncryptionType string   `json:"encryptionType"`
	URLs           []string `json:"urls"`
}

// DASH XML structures
type DashMPD struct {
	XMLName xml.Name `xml:"MPD"`
	Period  struct {
		AdaptationSet struct {
			Representation struct {
				SegmentTemplate struct {
					Initialization  string `xml:"initialization,attr"`
					Media           string `xml:"media,attr"`
					StartNumber     int    `xml:"startNumber,attr"`
					SegmentTimeline struct {
						S []struct {
							D int64 `xml:"d,attr"`
							R int   `xml:"r,attr"`
						} `xml:"S"`
					} `xml:"SegmentTimeline"`
				} `xml:"SegmentTemplate"`
			} `xml:"Representation"`
		} `xml:"AdaptationSet"`
	} `xml:"Period"`
}

func getTidalSessionPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "tidal_session.json"
	}
	dir := filepath.Join(home, ".fetchit")
	_ = os.MkdirAll(dir, 0755)
	return filepath.Join(dir, "tidal_session.json")
}

func loadTidalSession() (*TidalSession, error) {
	path := getTidalSessionPath()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sess TidalSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

func saveTidalSession(sess *TidalSession) error {
	path := getTidalSessionPath()
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

func basicAuthHeader(clientID, clientSecret string) string {
	raw := fmt.Sprintf("%s:%s", clientID, clientSecret)
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
}

func refreshTidalToken(sess *TidalSession) (*TidalSession, error) {
	formData := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {sess.RefreshToken},
		"client_id":     {tidalClientID},
	}

	req, err := http.NewRequest("POST", tidalAuthBaseURL+"/token", strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", basicAuthHeader(tidalClientID, tidalClientSecret))

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token refresh HTTP %d", resp.StatusCode)
	}

	var tr TidalTokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return nil, err
	}

	sess.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		sess.RefreshToken = tr.RefreshToken
	}
	sess.ExpiresIn = tr.ExpiresIn
	sess.ExpiresAt = time.Now().Unix() + tr.ExpiresIn
	if tr.User.UserID != 0 {
		sess.UserID = tr.User.UserID
	}

	_ = saveTidalSession(sess)
	return sess, nil
}

func performDeviceAuthorization() (*TidalSession, error) {
	formData := url.Values{
		"client_id": {tidalClientID},
		"scope":     {"r_usr w_usr w_sub"},
	}

	req, err := http.NewRequest("POST", tidalAuthBaseURL+"/device_authorization", strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("device auth request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("device auth returned HTTP %d", resp.StatusCode)
	}

	var dResp TidalDeviceAuthResponse
	if err := json.NewDecoder(resp.Body).Decode(&dResp); err != nil {
		return nil, err
	}

	verifyLink := dResp.VerificationURIComplete
	if verifyLink == "" {
		verifyLink = fmt.Sprintf("https://%s/%s", dResp.VerificationURI, dResp.UserCode)
	}

	fmt.Printf("\n%s╭────────────────────────────────────────────────────────────╮%s\n", colAccent, colReset)
	fmt.Printf("%s│%s %sTIDAL Official Device Authorization Required%s               %s│%s\n", colAccent, colReset, colBold, colReset, colAccent, colReset)
	fmt.Printf("%s│%s 1. Open:  %s%-47s%s  %s│%s\n", colAccent, colReset, colAccent, verifyLink, colReset, colAccent, colReset)
	fmt.Printf("%s│%s 2. Enter code if prompted: %s%-31s%s %s│%s\n", colAccent, colReset, colBold, dResp.UserCode, colReset, colAccent, colReset)
	fmt.Printf("%s╰────────────────────────────────────────────────────────────╯%s\n\n", colAccent, colReset)

	logPhase("Waiting for authorization in browser…")

	pollInterval := time.Duration(dResp.Interval) * time.Second
	if pollInterval < 2*time.Second {
		pollInterval = 5 * time.Second
	}
	deadline := time.Now().Add(time.Duration(dResp.ExpiresIn) * time.Second)

	for time.Now().Before(deadline) {
		time.Sleep(pollInterval)

		pollForm := url.Values{
			"client_id":   {tidalClientID},
			"device_code": {dResp.DeviceCode},
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"scope":       {"r_usr w_usr w_sub"},
		}

		pReq, err := http.NewRequest("POST", tidalAuthBaseURL+"/token", strings.NewReader(pollForm.Encode()))
		if err != nil {
			continue
		}
		pReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		pReq.Header.Set("Authorization", basicAuthHeader(tidalClientID, tidalClientSecret))

		pResp, err := client.Do(pReq)
		if err != nil {
			continue
		}

		var tr TidalTokenResponse
		_ = json.NewDecoder(pResp.Body).Decode(&tr)
		pResp.Body.Close()

		if pResp.StatusCode == http.StatusOK && tr.AccessToken != "" {
			logOK("TIDAL device authorized successfully!")
			sess := &TidalSession{
				AccessToken:  tr.AccessToken,
				RefreshToken: tr.RefreshToken,
				TokenType:    tr.TokenType,
				ExpiresIn:    tr.ExpiresIn,
				ExpiresAt:    time.Now().Unix() + tr.ExpiresIn,
				UserID:       tr.User.UserID,
			}
			_ = saveTidalSession(sess)
			return sess, nil
		}

		// sub_status 1002 means authorization pending
		if tr.SubStatus == 1002 || strings.Contains(tr.Error, "authorization_pending") {
			continue
		}

		if tr.Error != "" && !strings.Contains(tr.Error, "pending") {
			return nil, fmt.Errorf("TIDAL auth failed: %s (%s)", tr.Error, tr.ErrorDescription)
		}
	}

	return nil, errors.New("device authorization timed out")
}

func getTidalAccessToken() (string, error) {
	sess, err := loadTidalSession()
	if err == nil && sess != nil && sess.AccessToken != "" {
		if time.Now().Unix() < sess.ExpiresAt-60 {
			return sess.AccessToken, nil
		}
		if sess.RefreshToken != "" {
			if refreshed, rErr := refreshTidalToken(sess); rErr == nil {
				return refreshed.AccessToken, nil
			}
		}
	}

	newSess, err := performDeviceAuthorization()
	if err != nil {
		return "", err
	}
	return newSess.AccessToken, nil
}

func fetchTidalTrack(client *http.Client, token, country string, trackID string) (*TidalTrackItem, error) {
	if country == "" || country == "auto" {
		country = "US"
	}
	endpoint := fmt.Sprintf("%s/tracks/%s?countryCode=%s", tidalAPIBaseURL, trackID, country)
	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("track endpoint HTTP %d", resp.StatusCode)
	}

	var track TidalTrackItem
	if err := json.NewDecoder(resp.Body).Decode(&track); err != nil {
		return nil, err
	}
	return &track, nil
}

func fetchTidalAlbumTracks(client *http.Client, token, country, albumID string) (*TidalAlbumResponse, []TidalTrackItem, error) {
	if country == "" || country == "auto" {
		country = "US"
	}
	endpoint := fmt.Sprintf("%s/albums/%s?countryCode=%s", tidalAPIBaseURL, albumID, country)
	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	var album TidalAlbumResponse
	if err := json.NewDecoder(resp.Body).Decode(&album); err != nil {
		return nil, nil, err
	}

	// Fetch tracks
	tracksEndpoint := fmt.Sprintf("%s/albums/%s/tracks?countryCode=%s&limit=100", tidalAPIBaseURL, albumID, country)
	tReq, err := http.NewRequest("GET", tracksEndpoint, nil)
	if err != nil {
		return &album, nil, err
	}
	tReq.Header.Set("Authorization", "Bearer "+token)

	tResp, err := client.Do(tReq)
	if err != nil {
		return &album, nil, err
	}
	defer tResp.Body.Close()

	var trackList TidalTrackList
	if err := json.NewDecoder(tResp.Body).Decode(&trackList); err != nil {
		return &album, nil, err
	}

	return &album, trackList.Items, nil
}

func fetchTidalPlaylistTracks(client *http.Client, token, country, playlistUUID string) (string, []TidalTrackItem, error) {
	if country == "" || country == "auto" {
		country = "US"
	}
	endpoint := fmt.Sprintf("%s/playlists/%s?countryCode=%s", tidalAPIBaseURL, playlistUUID, country)
	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()

	var pl TidalPlaylistResponse
	if err := json.NewDecoder(resp.Body).Decode(&pl); err != nil {
		return "", nil, err
	}

	var tracks []TidalTrackItem
	offset := 0
	limit := 100

	for {
		itemsEndpoint := fmt.Sprintf("%s/playlists/%s/items?countryCode=%s&limit=%d&offset=%d", tidalAPIBaseURL, playlistUUID, country, limit, offset)
		iReq, err := http.NewRequest("GET", itemsEndpoint, nil)
		if err != nil {
			break
		}
		iReq.Header.Set("Authorization", "Bearer "+token)

		iResp, err := client.Do(iReq)
		if err != nil {
			break
		}

		var itemsResp TidalPlaylistItemsResponse
		_ = json.NewDecoder(iResp.Body).Decode(&itemsResp)
		iResp.Body.Close()

		if len(itemsResp.Items) == 0 {
			break
		}

		for _, item := range itemsResp.Items {
			if item.Item.ID != 0 {
				tracks = append(tracks, item.Item)
			}
		}

		offset += len(itemsResp.Items)
		if offset >= itemsResp.TotalNumberOfItems || len(itemsResp.Items) < limit {
			break
		}
	}

	return pl.Title, tracks, nil
}

func mapTidalQuality(cfgQuality, cfgFormat string) string {
	if cfgFormat == "mp3" || cfgQuality == "128" {
		return "LOW"
	}
	if cfgQuality == "320" {
		return "HIGH"
	}
	if strings.EqualFold(cfgQuality, "hi-res") || strings.EqualFold(cfgQuality, "hires") {
		return "HI_RES_LOSSLESS"
	}
	return "LOSSLESS"
}

func parseDashManifest(manifestXML string) ([]string, error) {
	var mpd DashMPD
	if err := xml.Unmarshal([]byte(manifestXML), &mpd); err != nil {
		return nil, fmt.Errorf("xml unmarshal error: %w", err)
	}

	tpl := mpd.Period.AdaptationSet.Representation.SegmentTemplate
	initPath := tpl.Initialization
	mediaTemplate := tpl.Media
	startNum := tpl.StartNumber
	if startNum <= 0 {
		startNum = 1
	}

	if initPath == "" || mediaTemplate == "" {
		return nil, errors.New("missing initialization or media in SegmentTemplate")
	}

	var segmentURLs []string
	segmentURLs = append(segmentURLs, initPath)

	currentNum := startNum
	for _, s := range tpl.SegmentTimeline.S {
		reps := s.R
		if reps < 0 {
			reps = 0
		}
		for i := 0; i <= reps; i++ {
			urlStr := strings.ReplaceAll(mediaTemplate, "$Number$", strconv.Itoa(currentNum))
			segmentURLs = append(segmentURLs, urlStr)
			currentNum++
		}
	}

	return segmentURLs, nil
}

func downloadOfficialTidalTrack(client *http.Client, cfg *Config, token string, track *TidalTrackItem, destPath string, spinnerIdx *int32) error {
	quality := mapTidalQuality(cfg.Quality, cfg.Format)
	endpoint := fmt.Sprintf("%s/tracks/%d/playbackinfo?audioquality=%s&playbackmode=STREAM&assetpresentation=FULL",
		tidalAPIBaseURL, track.ID, quality)

	req, err := http.NewRequest("GET", endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("playbackinfo HTTP %d", resp.StatusCode)
	}

	var pb TidalPlaybackInfo
	if err := json.NewDecoder(resp.Body).Decode(&pb); err != nil {
		return err
	}

	manifestBytes, err := base64.StdEncoding.DecodeString(pb.Manifest)
	if err != nil {
		return fmt.Errorf("manifest base64 decode failed: %w", err)
	}

	tmpFile := destPath + ".part"
	_ = os.MkdirAll(filepath.Dir(tmpFile), 0755)

	out, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	defer func() {
		out.Close()
		_ = os.Remove(tmpFile)
	}()

	manifestStr := string(manifestBytes)

	// Check if manifest is BTS JSON or DASH XML
	if strings.HasPrefix(strings.TrimSpace(manifestStr), "{") {
		var bts TidalBTSManifest
		if err := json.Unmarshal(manifestBytes, &bts); err != nil {
			return fmt.Errorf("failed to parse BTS manifest: %w", err)
		}
		if len(bts.URLs) == 0 {
			return errors.New("empty stream URLs in BTS manifest")
		}

		streamReq, err := http.NewRequest("GET", bts.URLs[0], nil)
		if err != nil {
			return err
		}
		sResp, err := client.Do(streamReq)
		if err != nil {
			return err
		}
		defer sResp.Body.Close()

		if sResp.StatusCode != http.StatusOK {
			return fmt.Errorf("stream fetch HTTP %d", sResp.StatusCode)
		}

		totalSize := sResp.ContentLength
		var downloaded int64
		buf := make([]byte, 64*1024)
		for {
			n, rErr := sResp.Body.Read(buf)
			if n > 0 {
				if _, wErr := out.Write(buf[:n]); wErr != nil {
					return wErr
				}
				downloaded += int64(n)
				if totalSize > 0 && isTerminalStdout && !cfg.Verbose {
					pct := float64(downloaded) / float64(totalSize) * 100.0
					idx := atomic.AddInt32(spinnerIdx, 1)
					drawProgressBar(int(idx), pct, "", "", "downloading TIDAL stream…")
				}
			}
			if rErr != nil {
				if errors.Is(rErr, io.EOF) {
					break
				}
				return rErr
			}
		}
	} else {
		// DASH MPD XML — fetch segments with bounded concurrency, write in order.
		segments, err := parseDashManifest(manifestStr)
		if err != nil {
			return fmt.Errorf("failed to parse DASH manifest: %w", err)
		}

		totalSegs := len(segments)
		const maxConcurrentSegs = 4

		// Pre-fetch segments in parallel with semaphore; collect in order.
		type segResult struct {
			data []byte
			err  error
		}
		results := make([]segResult, totalSegs)
		sem := make(chan struct{}, maxConcurrentSegs)

		eg, _ := errgroup.WithContext(context.Background())
		for sIdx := range segments {
			sIdx := sIdx
			segURL := segments[sIdx]
			eg.Go(func() error {
				sem <- struct{}{}
				defer func() { <-sem }()

				segReq, err := http.NewRequest("GET", segURL, nil)
				if err != nil {
					results[sIdx] = segResult{err: err}
					return nil
				}
				segResp, err := client.Do(segReq)
				if err != nil {
					results[sIdx] = segResult{err: err}
					return nil
				}
				defer segResp.Body.Close()
				if segResp.StatusCode != http.StatusOK {
					results[sIdx] = segResult{err: fmt.Errorf("segment %d HTTP %d", sIdx, segResp.StatusCode)}
					return nil
				}
				data, rErr := io.ReadAll(segResp.Body)
				results[sIdx] = segResult{data: data, err: rErr}
				return nil
			})
		}
		if err := eg.Wait(); err != nil {
			return err
		}

		// Write segments in order.
		for sIdx, res := range results {
			if res.err != nil {
				return res.err
			}
			if _, wErr := out.Write(res.data); wErr != nil {
				return wErr
			}
			if isTerminalStdout && !cfg.Verbose {
				pct := float64(sIdx+1) / float64(totalSegs) * 100.0
				idx := atomic.AddInt32(spinnerIdx, 1)
				drawProgressBar(int(idx), pct, "", "", fmt.Sprintf("chunk %d/%d…", sIdx+1, totalSegs))
			}
		}
	}

	out.Close()
	clearLine()

	return os.Rename(tmpFile, destPath)
}

func getTidalCoverURL(coverUUID string) string {
	if coverUUID == "" {
		return ""
	}
	formatted := strings.ReplaceAll(coverUUID, "-", "/")
	return fmt.Sprintf("https://resources.tidal.com/images/%s/1280x1280.jpg", formatted)
}

func joinTidalArtists(artists []TidalArtist, single TidalArtist) string {
	var names []string
	for _, a := range artists {
		if n := strings.TrimSpace(a.Name); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 && strings.TrimSpace(single.Name) != "" {
		names = append(names, strings.TrimSpace(single.Name))
	}
	return strings.Join(names, ", ")
}

// extractOfficialTidalTrackMeta converts Official Tidal API structs into TrackMeta and 1280px cover URL.
func extractOfficialTidalTrackMeta(trk TidalTrackItem, albumResp *TidalAlbumResponse, isAlbumOrPlaylist bool, idx, totalTracks int) (TrackMeta, string) {
	artist := joinTidalArtists(trk.Artists, trk.Artist)

	albumTitle := strings.TrimSpace(trk.Album.Title)
	albumCover := strings.TrimSpace(trk.Album.Cover)
	releaseDate := strings.TrimSpace(trk.Album.ReleaseDate)
	albumArtist := joinTidalArtists(trk.Album.Artists, TidalArtist{})
	albumTrackCount := trk.Album.NumberOfTracks

	if albumResp != nil {
		if albumTitle == "" {
			albumTitle = strings.TrimSpace(albumResp.Title)
		}
		if albumCover == "" {
			albumCover = strings.TrimSpace(albumResp.Cover)
		}
		if releaseDate == "" {
			releaseDate = strings.TrimSpace(albumResp.ReleaseDate)
		}
		if albumArtist == "" {
			albumArtist = joinTidalArtists(albumResp.Artists, TidalArtist{})
		}
		if albumTrackCount <= 0 {
			albumTrackCount = albumResp.NumberOfTracks
		}
	}
	if albumArtist == "" && albumTitle != "" {
		albumArtist = artist
	}

	trackNum := trk.TrackNumber
	if trackNum <= 0 && (isAlbumOrPlaylist || totalTracks > 1) {
		trackNum = idx + 1
	}

	total := albumTrackCount
	if total <= 0 && isAlbumOrPlaylist && totalTracks > 0 {
		total = totalTracks
	}

	return TrackMeta{
		Title:       strings.TrimSpace(trk.Title),
		Artist:      artist,
		Album:       albumTitle,
		AlbumArtist: albumArtist,
		TrackNumber: trackNum,
		TotalTracks: total,
		DiscNumber:  trk.VolumeNumber,
		Date:        NormalizeDateTag(releaseDate),
	}, getTidalCoverURL(albumCover)
}

// runOfficialTidalDownload handles Tidal downloads using Tidal's official API.
func runOfficialTidalDownload(cfg *Config, binDir, tidalURL string) ([]string, error) {
	client := &http.Client{Timeout: 45 * time.Second}

	token, err := getTidalAccessToken()
	if err != nil {
		return nil, fmt.Errorf("official TIDAL authentication failed: %w", err)
	}

	parsed, err := parseTidalURL(tidalURL)
	if err != nil {
		return nil, err
	}

	var tracksToDownload []TidalTrackItem
	var albumMeta *TidalAlbumResponse
	var albumOrPlaylistTitle string
	isPlaylistMode := false

	country := cfg.Country
	if country == "" || country == "auto" {
		country = "US"
	}

	switch parsed.Type {
	case "track":
		trk, err := fetchTidalTrack(client, token, country, parsed.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch track: %w", err)
		}
		albumOrPlaylistTitle = trk.Album.Title
		tracksToDownload = []TidalTrackItem{*trk}
	case "album":
		isPlaylistMode = true
		alb, trks, err := fetchTidalAlbumTracks(client, token, country, parsed.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch album: %w", err)
		}
		albumMeta = alb
		if alb != nil {
			albumOrPlaylistTitle = alb.Title
		}
		tracksToDownload = trks
	case "playlist":
		isPlaylistMode = true
		title, trks, err := fetchTidalPlaylistTracks(client, token, country, parsed.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch playlist: %w", err)
		}
		albumOrPlaylistTitle = title
		tracksToDownload = trks
	default:
		return nil, fmt.Errorf("unsupported Tidal type: %s", parsed.Type)
	}

	if len(tracksToDownload) == 0 {
		return nil, errors.New("no tracks retrieved from official TIDAL API")
	}

	var savedFiles []string
	var spinnerIdx int32
	coverCache := NewCoverCache()
	coverClient := &http.Client{Timeout: coverFetchTimeout}

	for i, trk := range tracksToDownload {
		trackNum := trk.TrackNumber
		if trackNum == 0 {
			trackNum = i + 1
		}

		artistStr := joinTidalArtists(trk.Artists, trk.Artist)

		namingOpts := cfg.NamingOpts
		if isPlaylistMode && !cfg.ExplicitNumbering {
			namingOpts.IncludeNumbering = true
		}

		meta := FileMeta{
			Title:       trk.Title,
			Artist:      artistStr,
			Album:       albumOrPlaylistTitle,
			TrackNumber: trackNum,
			Extension:   "flac",
		}
		baseName, namerErr := generateFilename(meta, namingOpts)
		if namerErr != nil {
			if cfg.Verbose {
				logWarn(fmt.Sprintf("custom namer: %v — failsafe filename applied: %s", namerErr, baseName))
			} else {
				logWarn(fmt.Sprintf("namer: no input, using failsafe %s", baseName))
			}
		}
		destPath := filepath.Join(cfg.OutputDir, baseName)

		logPhase(fmt.Sprintf("[%d/%d] Fetching (Official API): %s", i+1, len(tracksToDownload), trk.Title))

		if err := downloadOfficialTidalTrack(client, cfg, token, &trk, destPath, &spinnerIdx); err != nil {
			logWarn(fmt.Sprintf("download failed for '%s': %v", trk.Title, err))
			continue
		}

		// Transcode if mp3 requested BEFORE tagging/cover embed
		if strings.EqualFold(cfg.Format, "mp3") {
			if converted, tErr := transcodeAudio(binDir, destPath, "mp3"); tErr == nil {
				destPath = converted
			}
		}

		if !cfg.NoTags || !cfg.NoCover {
			tm, coverURL := extractOfficialTidalTrackMeta(trk, albumMeta, isPlaylistMode, i, len(tracksToDownload))
			var cover []byte
			if !cfg.NoCover && coverURL != "" {
				cover = coverCache.GetOrFetch(binDir, coverURL, coverClient, nil)
			}
			_ = EmbedBasicMetadataWithOptions(destPath, tm, cover, MetadataOptions{
				BinDir:  binDir,
				NoTags:  cfg.NoTags,
				NoCover: cfg.NoCover,
			})
		}

		cleanupIntermediateFiles(destPath)
		logOK(fmt.Sprintf("Saved: %s", filepath.Base(destPath)))
		savedFiles = append(savedFiles, destPath)
	}

	return savedFiles, nil
}

// ---------------------------------------------------------------------------
// Main Tidal Orchestrator (Lucida first, fallback to Official API)
// ---------------------------------------------------------------------------

// runTidalDownload handles Tidal downloads by trying Lucida first, falling back to Official API.
func runTidalDownload(cfg *Config, binDir, rawURL string) ([]string, error) {
	lucidaClient := newLucidaHTTPClient(cfg)

	// Step 1: Attempt via Lucida proxy
	logPhase(fmt.Sprintf("Attempting Lucida engine for %s…", rawURL))
	saved, err := tryLucidaTidalDownload(cfg, binDir, lucidaClient, rawURL)
	if err == nil && len(saved) > 0 {
		return saved, nil
	}

	// Step 2: Fallback to Official Tidal API
	var cfErr lucidaCFError
	if errors.As(err, &cfErr) {
		logWarn("lucida.to is blocked by Cloudflare captcha")
	} else if err != nil {
		logWarn(fmt.Sprintf("Lucida unavailable (%v)", err))
	}
	logPhase("Falling back to official TIDAL API engine…")

	return runOfficialTidalDownload(cfg, binDir, rawURL)
}

type TidalURLInfo = tidalURLInfo

var (
	IsTidalURL                    = isTidalURL
	RunTidalDownload              = runTidalDownload
	ParseTidalURL                 = parseTidalURL
	ParseDashManifest             = parseDashManifest
	MapTidalQuality               = mapTidalQuality
	GetTidalCoverURL              = getTidalCoverURL
	ExtractLucidaTrackMeta        = extractLucidaTrackMeta
	ExtractOfficialTidalTrackMeta = extractOfficialTidalTrackMeta
	UpgradeTidalLucidaCoverURL    = upgradeTidalLucidaCoverURL
)
