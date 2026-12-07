package core

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	taoguoPublicKey    = "bc3b7d245ebe4351a95bcf04b333e975"
	taoguoSignSecret   = "bc3b7d245ebe4351a95bcf04b333e975ab2dca3674294afd93ac62c00879228c"
	taoguoAppID        = "90046"
	taoguoCatalogSize  = 20
	taoguoSearchSize   = 30
	taoguoAggregateMax = 200
	taoguoCategoryMax  = 36
	taoguoClientKey    = "efgQRSTZhijKopqr2345"
	taoguoClientSecret = "efgQRSTZhijKopqr2345"

	taoguoTokenFile    = "taoguo-token.json"
	taoguoCategoryTTL  = 6 * time.Hour
	taoguoRequestLimit = 15 * time.Second
	taoguoCENCScheme   = "taoguo-cenc://"
)

var (
	taoguoContentURL  = "https://sspapi.mangolm.com"
	taoguoOpenBaseURL = "https://content-open.douyin.com"
	taoguoOauthURL    = "https://open.douyin.com"
)

type taoguoTokenState struct {
	AccessToken       string    `json:"accessToken"`
	RefreshToken      string    `json:"refreshToken"`
	AuthorizationCode string    `json:"authorizationCode,omitempty"`
	AppID             string    `json:"appId,omitempty"`
	OpenID            string    `json:"openId,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

var taoguoTokens struct {
	sync.Mutex
	entries map[string]taoguoTokenState
}

func taoguoCachedToken(key string) (taoguoTokenState, bool) {
	taoguoTokens.Lock()
	defer taoguoTokens.Unlock()
	entry, found := taoguoTokens.entries[key]
	return entry, found
}

func taoguoRememberToken(key string, entry taoguoTokenState) {
	taoguoTokens.Lock()
	if taoguoTokens.entries == nil {
		taoguoTokens.entries = map[string]taoguoTokenState{}
	}
	taoguoTokens.entries[key] = entry
	taoguoTokens.Unlock()
}

var taoguoCategories struct {
	sync.Mutex
	entries   []nativeCategory
	expiresAt time.Time
}

var taoguoFallbackCategories = []duanjuCategory{
	{ID: "", Name: "全部"},
	{ID: "都市", Name: "都市"},
	{ID: "爱情", Name: "爱情"},
	{ID: "甜宠", Name: "甜宠"},
	{ID: "逆袭", Name: "逆袭"},
	{ID: "战神", Name: "战神"},
	{ID: "古装", Name: "古装"},
	{ID: "穿越", Name: "穿越"},
	{ID: "重生", Name: "重生"},
	{ID: "萌宝", Name: "萌宝"},
	{ID: "悬疑", Name: "悬疑"},
	{ID: "喜剧", Name: "喜剧"},
	{ID: "家庭伦理", Name: "家庭伦理"},
	{ID: "豪门", Name: "豪门"},
	{ID: "职场", Name: "职场"},
	{ID: "青春", Name: "青春"},
}

func (d *Downloader) taoguoContentBase() string {
	if base := d.duanjuBaseURL(sourceTaoguo); base != "" {
		return base
	}
	return taoguoContentURL
}

func taoguoAuthPayload(extra map[string]any) map[string]any {
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	payload := map[string]any{
		"appId":     taoguoAppID,
		"publicKey": taoguoPublicKey,
		"timeStamp": stamp,
		"apiToken":  duanjuMD5(taoguoSignSecret + stamp),
	}
	for key, value := range extra {
		payload[key] = value
	}
	return payload
}

func (d *Downloader) taoguoPost(ctx context.Context, path string, items []map[string]any) (map[string]any, error) {
	body, err := json.Marshal(taoguoAuthPayload(map[string]any{"impInfo": items}))
	if err != nil {
		return nil, err
	}
	base := d.taoguoContentBase()
	response, err := d.duanjuJSON(ctx, duanjuRequest{
		Source:  sourceTaoguo,
		Method:  http.MethodPost,
		Address: base + path,
		Referer: base + "/",
		Headers: map[string]string{"Content-Type": "application/json"},
		Body:    body,
		Timeout: taoguoRequestLimit,
	})
	if err != nil {
		return nil, err
	}
	if success, ok := response["success"].(bool); ok && !success {
		message := duanjuFindString(response, "msg", "message")
		if message == "" {
			message = "接口未返回有效数据"
		}
		return nil, fmt.Errorf("%s：%s", duanjuSourceName(sourceTaoguo), message)
	}
	return response, nil
}

func taoguoImpInfo(appID string, keyword string, page, pageSize int, tag string) map[string]any {
	return map[string]any{
		"appId":    appID,
		"keyword":  keyword,
		"pageNum":  page,
		"pageSize": pageSize,
		"tag":      tag,
	}
}

func taoguoTags(node map[string]any) []string {
	raw := duanjuFindString(node, "tags", "tag_list", "tagList")
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	var tags []string
	for _, entry := range strings.Split(raw, ",") {
		tag := strings.TrimSpace(duanjuPlainText(entry))
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags
}

func taoguoCover(base string, node map[string]any) string {
	for _, entry := range duanjuFindList(node, "covers", "cover_list", "coverInfoList") {
		mapped, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if address := providerCoverAddress(mapped["url"], base); address != "" {
			return address
		}
	}
	return duanjuCover(base, node, "cover", "cover_url", "coverUrl", "image")
}

func taoguoDramaFromNode(node map[string]any, base string) Drama {
	id := duanjuFindString(node, "series_id", "seriesId", "album_id", "albumId", "id")
	if id == "" {
		return Drama{}
	}
	total := duanjuFindInt(node, "seq_count", "seqCount", "seqs_count", "seqsCount", "total")
	tags := taoguoTags(node)
	title := duanjuPlainText(duanjuFindString(node, "series_name", "seriesName", "title", "name"))
	drama := Drama{
		ID:            providerDramaID(sourceTaoguo, id),
		Source:        sourceTaoguo,
		SourceID:      id,
		Title:         title,
		Name:          title,
		Intro:         duanjuPlainText(duanjuFindString(node, "intro", "description", "desc")),
		Cover:         taoguoCover(base, node),
		EpisodeCount:  json.Number(strconv.Itoa(total)),
		Category:      duanjuCSV(tags),
		Tags:          tags,
		ChannelName:   duanjuSourceName(sourceTaoguo),
		ReleaseStatus: duanjuReleaseStatus(duanjuFindString(node, "update_status", "updateStatus"), total, 0),
	}
	if charged, ok := node["is_charge"].(bool); ok && charged {
		vip := true
		drama.VIP = &vip
	}
	return drama
}

func taoguoDramaList(value any, base string) []Drama {
	rows, ok := value.([]any)
	if !ok {
		return nil
	}
	items := make([]Drama, 0, len(rows))
	for _, entry := range rows {
		node, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if drama := taoguoDramaFromNode(node, base); drama.ID != "" {
			items = append(items, drama)
		}
	}
	return items
}

func (d *Downloader) fetchTaoguoCatalogPage(ctx context.Context, page int, category string) ([]Drama, bool, error) {
	if page < 1 {
		page = 1
	}
	tag := strings.TrimSpace(category)
	response, err := d.taoguoPost(ctx, "/video/mgSdkVideo/tag", []map[string]any{
		taoguoImpInfo(taoguoAppID, "", page, taoguoCatalogSize, tag),
	})
	if err != nil {
		return nil, false, err
	}
	data := duanjuFindMap(response, "data")
	if data == nil {
		return nil, false, fmt.Errorf("%s未返回目录数据", duanjuSourceName(sourceTaoguo))
	}
	items := taoguoDramaList(data["list"], d.taoguoContentBase())
	pages := duanjuFindInt(data, "pages")
	return items, pages > page, nil
}

func (d *Downloader) searchTaoguo(ctx context.Context, query string) ([]Drama, error) {
	keyword := strings.TrimSpace(query)
	if keyword == "" {
		return nil, errors.New("请输入要搜索的剧名")
	}
	response, err := d.taoguoPost(ctx, "/video/mgSdkVideo/search", []map[string]any{
		taoguoImpInfo(taoguoAppID, keyword, 1, taoguoSearchSize, ""),
	})
	if err != nil {
		return nil, err
	}
	data := duanjuFindMap(response, "data")
	if data == nil {
		return nil, fmt.Errorf("%s未返回搜索结果", duanjuSourceName(sourceTaoguo))
	}
	items := taoguoDramaList(data["series_info"], d.taoguoContentBase())
	if len(items) == 0 {
		items = taoguoDramaList(data["list"], d.taoguoContentBase())
	}
	return items, nil
}

func (d *Downloader) fetchTaoguoCategories(ctx context.Context) ([]nativeCategory, error) {
	taoguoCategories.Lock()
	cached := taoguoCategories.entries
	fresh := time.Now().Before(taoguoCategories.expiresAt)
	taoguoCategories.Unlock()
	if fresh && len(cached) > 0 {
		return cached, nil
	}
	response, err := d.taoguoPost(ctx, "/video/mgSdkVideo/tag", []map[string]any{
		taoguoImpInfo(taoguoAppID, "", 1, taoguoAggregateMax, ""),
	})
	if err == nil {
		data := duanjuFindMap(response, "data")
		if categories := taoguoCategoryEntries(data["list"]); len(categories) > 0 {
			taoguoCategories.Lock()
			taoguoCategories.entries = categories
			taoguoCategories.expiresAt = time.Now().Add(taoguoCategoryTTL)
			taoguoCategories.Unlock()
			return categories, nil
		}
	}
	return taoguoStaticCategories(), nil
}

func taoguoCategoryEntries(value any) []nativeCategory {
	rows, ok := value.([]any)
	if !ok {
		return nil
	}
	counts := map[string]int{}
	for _, entry := range rows {
		node, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		for _, tag := range taoguoTags(node) {
			if len([]rune(tag)) > 8 {
				continue
			}
			counts[tag]++
		}
	}
	type ranked struct {
		name  string
		count int
	}
	rankedTags := make([]ranked, 0, len(counts))
	for name, count := range counts {
		rankedTags = append(rankedTags, ranked{name: name, count: count})
	}
	sort.Slice(rankedTags, func(i, j int) bool {
		if rankedTags[i].count != rankedTags[j].count {
			return rankedTags[i].count > rankedTags[j].count
		}
		return rankedTags[i].name < rankedTags[j].name
	})
	categories := make([]nativeCategory, 0, taoguoCategoryMax+1)
	categories = append(categories, nativeCategory{ID: "", Name: "全部"})
	for _, entry := range rankedTags {
		if len(categories) > taoguoCategoryMax {
			break
		}
		categories = append(categories, nativeCategory{ID: entry.name, Name: entry.name})
	}
	return categories
}

func taoguoStaticCategories() []nativeCategory {
	categories := make([]nativeCategory, 0, len(taoguoFallbackCategories))
	for _, entry := range taoguoFallbackCategories {
		categories = append(categories, nativeCategory{ID: entry.ID, Name: entry.Name})
	}
	return categories
}

func (d *Downloader) taoguoTokenPath() string {
	if d.cfg.dataDir == "" {
		return ""
	}
	return filepath.Join(d.cfg.dataDir, taoguoTokenFile)
}

func (d *Downloader) loadTaoguoToken() (taoguoTokenState, bool) {
	path := d.taoguoTokenPath()
	if path == "" {
		return taoguoTokenState{}, false
	}
	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return taoguoTokenState{}, false
	}
	return parseTaoguoToken(content)
}

func parseTaoguoToken(content []byte) (taoguoTokenState, bool) {
	var entry taoguoTokenState
	if json.Unmarshal(content, &entry) == nil && taoguoTokenUsable(entry) {
		return entry, true
	}
	var raw map[string]any
	if json.Unmarshal(content, &raw) == nil {
		for _, node := range []map[string]any{raw, duanjuFindMap(raw, "data")} {
			if node == nil {
				continue
			}
			access := duanjuFindString(node, "access_token", "accessToken", "token")
			refresh := duanjuFindString(node, "refresh_token", "refreshToken")
			code := duanjuFindString(node, "authorization_code", "authorizationCode", "code")
			if access == "" && refresh == "" && code == "" {
				continue
			}
			return taoguoTokenState{
				AccessToken:       access,
				RefreshToken:      refresh,
				AuthorizationCode: code,
				AppID:             duanjuFindString(node, "app_id", "appId"),
				OpenID:            duanjuFindString(node, "open_id", "openId"),
			}, true
		}
		return taoguoTokenState{}, false
	}
	if token := strings.TrimSpace(string(content)); token != "" && !strings.ContainsAny(token, " \r\n\t{}<>") {
		return taoguoTokenState{AccessToken: token}, true
	}
	return taoguoTokenState{}, false
}

type nativeSourceTokenStatus struct {
	Source     string    `json:"source"`
	Configured bool      `json:"configured"`
	HasAccess  bool      `json:"hasAccessToken"`
	HasRefresh bool      `json:"hasRefreshToken"`
	AppID      string    `json:"appId,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt,omitempty"`
}

func (d *Downloader) taoguoTokenStatus() nativeSourceTokenStatus {
	status := nativeSourceTokenStatus{Source: sourceTaoguo}
	entry, found := d.loadTaoguoToken()
	if !found {
		return status
	}
	status.Configured = true
	status.HasAccess = strings.TrimSpace(entry.AccessToken) != ""
	status.HasRefresh = strings.TrimSpace(entry.RefreshToken) != ""
	status.AppID = entry.AppID
	status.UpdatedAt = entry.UpdatedAt
	return status
}

func (d *Downloader) saveTaoguoTokenText(raw string) (nativeSourceTokenStatus, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nativeSourceTokenStatus{Source: sourceTaoguo}, errors.New("请粘贴 accessToken、refreshToken 或授权码")
	}
	entry, ok := parseTaoguoToken([]byte(text))
	if !ok {
		return nativeSourceTokenStatus{Source: sourceTaoguo}, errors.New("无法识别令牌内容：可粘贴 accessToken、refreshToken、authorizationCode 或抖音返回的 JSON")
	}
	if previous, found := d.loadTaoguoToken(); found {
		if strings.TrimSpace(entry.AppID) == "" {
			entry.AppID = previous.AppID
		}
		if strings.TrimSpace(entry.RefreshToken) == "" {
			entry.RefreshToken = previous.RefreshToken
		}
	}
	d.storeTaoguoToken(entry)
	return d.taoguoTokenStatus(), nil
}

func (d *Downloader) clearTaoguoToken() (nativeSourceTokenStatus, error) {
	path := d.taoguoTokenPath()
	if path != "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nativeSourceTokenStatus{Source: sourceTaoguo}, errors.New("删除令牌文件失败，请检查数据目录权限")
		}
		taoguoTokens.Lock()
		delete(taoguoTokens.entries, path)
		taoguoTokens.Unlock()
	}
	return nativeSourceTokenStatus{Source: sourceTaoguo}, nil
}

func (d *Downloader) storeTaoguoToken(entry taoguoTokenState) {
	path := d.taoguoTokenPath()
	if path == "" {
		return
	}
	entry.UpdatedAt = time.Now()
	encoded, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, encoded, 0o600)
	taoguoRememberToken(path, entry)
}

func taoguoTokenUsable(entry taoguoTokenState) bool {
	return strings.TrimSpace(entry.AccessToken) != "" ||
		strings.TrimSpace(entry.RefreshToken) != "" ||
		strings.TrimSpace(entry.AuthorizationCode) != ""
}

func (d *Downloader) taoguoAccessToken(ctx context.Context) (string, string, error) {
	path := d.taoguoTokenPath()
	if path != "" {
		if cached, found := taoguoCachedToken(path); found && strings.TrimSpace(cached.AccessToken) != "" {
			return cached.AccessToken, firstNonEmpty(cached.AppID, taoguoAppID), nil
		}
	}
	entry, found := d.loadTaoguoToken()
	if !found {
		return "", "", errors.New("桃果需要抖音授权令牌：请在数据目录放置 taoguo-token.json（accessToken、refreshToken 或 authorizationCode）后重试")
	}
	switch {
	case strings.TrimSpace(entry.AccessToken) != "":
	case strings.TrimSpace(entry.RefreshToken) != "":
		refreshed, err := d.exchangeTaoguoToken(ctx, entry, "/oauth/refresh_token/", url.Values{
			"refresh_token": {strings.TrimSpace(entry.RefreshToken)},
			"grant_type":    {"refresh_token"},
		})
		if err != nil {
			return "", "", err
		}
		entry = refreshed
	case strings.TrimSpace(entry.AuthorizationCode) != "":
		exchanged, err := d.exchangeTaoguoToken(ctx, entry, "/oauth/access_token/", url.Values{
			"code":       {strings.TrimSpace(entry.AuthorizationCode)},
			"grant_type": {"authorization_code"},
		})
		if err != nil {
			return "", "", err
		}
		entry = exchanged
	default:
		return "", "", errors.New("桃果令牌文件没有可用的 accessToken、refreshToken 或 authorizationCode")
	}
	if path != "" {
		taoguoRememberToken(path, entry)
	}
	return entry.AccessToken, firstNonEmpty(entry.AppID, taoguoAppID), nil
}

func (d *Downloader) exchangeTaoguoToken(ctx context.Context, entry taoguoTokenState, path string, form url.Values) (taoguoTokenState, error) {
	form.Set("client_key", taoguoClientKey)
	form.Set("client_secret", taoguoClientSecret)
	response, err := d.duanjuJSON(ctx, duanjuRequest{
		Source:  sourceTaoguo,
		Method:  http.MethodPost,
		Address: strings.TrimRight(taoguoOauthURL, "/") + path,
		Form:    form,
		Timeout: taoguoRequestLimit,
	})
	if err != nil {
		return entry, fmt.Errorf("桃果换取授权令牌失败：%w", err)
	}
	data := duanjuFindMap(response, "data")
	token := duanjuFindString(data, "access_token", "accessToken")
	if token == "" {
		reason := duanjuFindString(data, "description", "message")
		if reason == "" {
			reason = "抖音未返回授权令牌"
		}
		return entry, fmt.Errorf("桃果换取授权令牌失败：%s", reason)
	}
	updated := taoguoTokenState{
		AccessToken:  token,
		RefreshToken: firstNonEmpty(duanjuFindString(data, "refresh_token", "refreshToken"), entry.RefreshToken),
		AppID:        firstNonEmpty(entry.AppID, taoguoAppID),
		OpenID:       firstNonEmpty(duanjuFindString(data, "open_id", "openId"), entry.OpenID),
	}
	d.storeTaoguoToken(updated)
	return updated, nil
}

func (d *Downloader) fetchTaoguoDetail(ctx context.Context, sourceID string) (Drama, []Chapter, error) {
	name := duanjuSourceName(sourceTaoguo)
	token, appID, err := d.taoguoAccessToken(ctx)
	if err != nil {
		return Drama{}, nil, err
	}
	query := url.Values{}
	query.Set("series_id", sourceID)
	query.Set("page", "1")
	query.Set("count", "300")
	query.Set("lock_index", "0")
	query.Set("unlock_num", "0")
	query.Set("app_id", appID)
	response, err := d.duanjuJSON(ctx, duanjuRequest{
		Source:  sourceTaoguo,
		Address: strings.TrimRight(taoguoOpenBaseURL, "/") + "/aweme/open/export_sdk/series/detail?" + query.Encode(),
		Referer: "https://www.douyin.com/",
		Headers: map[string]string{"access-token": token},
		Timeout: taoguoRequestLimit,
	})
	if err != nil {
		return Drama{}, nil, err
	}
	if code := duanjuFindInt(response, "err_no", "errNo", "status_code"); code != 0 {
		tips := duanjuFindString(response, "err_tips", "errTips", "message")
		if tips == "" {
			tips = "开放平台拒绝了本次请求"
		}
		return Drama{}, nil, fmt.Errorf("%s详情读取失败：%s", name, tips)
	}
	data := duanjuFindMap(response, "data")
	if data == nil {
		return Drama{}, nil, fmt.Errorf("%s未返回剧集资料", name)
	}
	drama := taoguoAlbumDrama(data, sourceID)
	chapters := taoguoEpisodeChapters(data, sourceID)
	if len(chapters) == 0 {
		return drama, nil, fmt.Errorf("%s未返回可播放分集", name)
	}
	sortDuanjuChapters(chapters)
	if drama.Title == "" {
		drama.Title = "第 " + sourceID + " 号短剧"
	}
	drama.EpisodeCount = json.Number(strconv.Itoa(len(chapters)))
	return drama, chapters, nil
}

func taoguoAlbumDrama(data map[string]any, sourceID string) Drama {
	album := duanjuFindMap(data, "open_album_info", "openAlbumInfo", "album_info", "albumInfo")
	if album != nil {
		if inner := duanjuFindMap(album, "album_info", "albumInfo", "m_open_album_info"); inner != nil {
			album = inner
		}
	}
	if album == nil {
		if raw := duanjuFindString(data, "album_info_str", "albumInfoStr"); raw != "" {
			var decoded map[string]any
			if json.Unmarshal([]byte(raw), &decoded) == nil {
				album = decoded
			}
		}
	}
	if album == nil {
		album = data
	}
	drama := taoguoDramaFromNode(album, taoguoContentURL)
	drama.ID, drama.Source, drama.SourceID = providerDramaID(sourceTaoguo, sourceID), sourceTaoguo, sourceID
	if drama.ReleaseStatus == "" {
		drama.ReleaseStatus = duanjuReleaseStatus("", taoguoTotalEpisodes(drama), 0)
	}
	return drama
}

func taoguoTotalEpisodes(drama Drama) int {
	if drama.EpisodeCount == nil {
		return 0
	}
	number, err := strconv.Atoi(strings.TrimSpace(nativeText(drama.EpisodeCount)))
	if err != nil {
		return 0
	}
	return number
}

func taoguoEpisodeChapters(data map[string]any, sourceID string) []Chapter {
	packs := taoguoEpisodePacks(data)
	chapters := make([]Chapter, 0, len(packs))
	referer := "https://www.douyin.com/"
	for index, pack := range packs {
		info := duanjuFindMap(pack, "episode_info", "episodeInfo")
		video := duanjuFindMap(pack, "video_info", "videoInfo")
		seq := 0
		title := ""
		address := ""
		if info != nil {
			seq = duanjuFindInt(info, "seq", "episode_seq", "episodeSeq")
			title = duanjuFindString(info, "title")
			address = duanjuFindString(info, "url", "app_url", "appUrl")
		}
		spade := ""
		if video != nil {
			model := duanjuFindString(video, "video_model_json", "videoModleJson", "videoModelJson")
			if modelURL, modelSpade := taoguoVideoModel(model); modelURL != "" {
				address, spade = modelURL, modelSpade
			}
		}
		if !isProviderHTTPMediaURL(address) && spade == "" {
			continue
		}
		if seq <= 0 {
			seq = index + 1
		}
		chapters = append(chapters, duanjuChapter(sourceTaoguo, sourceID, seq, title, taoguoPlayAddress(address, spade), "", referer))
	}
	return chapters
}

func taoguoEpisodePacks(data map[string]any) []map[string]any {
	if raw := duanjuFindString(data, "episode_pack_str", "episodePackStr"); raw != "" {
		var decoded []any
		if json.Unmarshal([]byte(raw), &decoded) == nil {
			if packs := duanjuMapList(decoded); len(packs) > 0 {
				return packs
			}
		}
	}
	for _, key := range []string{"episode_packs", "episodePacks", "m_episode_packs", "mEpisodePacks"} {
		if packs := duanjuMapList(data[key]); len(packs) > 0 {
			return packs
		}
	}
	return nil
}

func taoguoVideoModel(raw string) (string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	var model map[string]any
	if json.Unmarshal([]byte(raw), &model) != nil {
		return "", ""
	}
	for _, entry := range duanjuFindList(model, "video_list", "videoList") {
		node, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"video_4", "video_3", "video_2", "video_1"} {
			variant := duanjuFindMap(node, key)
			if variant == nil {
				continue
			}
			address := duanjuFindString(variant, "main_url", "backup_url", "url")
			if !isProviderHTTPMediaURL(address) {
				continue
			}
			spade := duanjuFindString(duanjuFindMap(variant, "encrypt_info", "encryptInfo"), "spade_a", "spadeA")
			return address, spade
		}
	}
	return "", ""
}

func taoguoPlayAddress(address, spade string) string {
	address = strings.TrimSpace(address)
	if address == "" || spade == "" {
		return address
	}
	key, err := hongguoContentKey(spade)
	if err != nil || len(key) != 16 {
		return address
	}
	return taoguoCENCScheme + base64.RawURLEncoding.EncodeToString([]byte(address)) + "#" + hex.EncodeToString(key)
}

func (d *Downloader) resolveTaoguoMedia(ctx context.Context, task Task) (providerMedia, error) {
	name := duanjuSourceName(sourceTaoguo)
	address := strings.TrimSpace(task.Chapter.VideoURL)
	referer := firstNonEmpty(task.Chapter.Referer, "https://www.douyin.com/")
	if !strings.HasPrefix(address, taoguoCENCScheme) && (!isProviderHTTPMediaURL(address) || !duanjuLooksLikeMedia(address)) {
		if source, sourceID, valid := splitProviderDramaID(task.DramaID); valid {
			if _, chapters, err := d.fetchDuanjuDetail(ctx, source, sourceID); err == nil {
				for _, fresh := range chapters {
					if fresh.ID == task.Chapter.ID {
						address = fresh.VideoURL
						referer = firstNonEmpty(fresh.Referer, referer)
						break
					}
				}
			}
		}
	}
	if strings.HasPrefix(address, taoguoCENCScheme) {
		return d.taoguoCENCMedia(ctx, address, referer, name)
	}
	if !isProviderHTTPMediaURL(address) {
		return providerMedia{}, fmt.Errorf("%s未返回有效播放地址，请刷新章节后重试", name)
	}
	return d.prepareWebProviderMedia(ctx, providerMedia{URL: address, Referer: referer}, name)
}

func (d *Downloader) taoguoCENCMedia(ctx context.Context, address, referer, name string) (providerMedia, error) {
	payload := strings.TrimPrefix(address, taoguoCENCScheme)
	parts := strings.SplitN(payload, "#", 2)
	if len(parts) != 2 {
		return providerMedia{}, fmt.Errorf("%s播放信息已失效，请刷新章节后重试", name)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || !isProviderHTTPMediaURL(string(decoded)) {
		return providerMedia{}, fmt.Errorf("%s播放地址无法解析，请刷新章节后重试", name)
	}
	key, err := hex.DecodeString(parts[1])
	if err != nil || len(key) != 16 {
		return providerMedia{}, fmt.Errorf("%s播放密钥不可用，请刷新章节后重试", name)
	}
	return d.prepareWebProviderMedia(ctx, providerMedia{URL: string(decoded), Referer: referer, CENCKey: key}, name)
}
