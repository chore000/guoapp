package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

var hongguoRankingMetric = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?[万亿]?热度$`)

// 榜单卡片底部的「作品互动数据」：66.7万收藏 / 187.3万点赞。
var hongguoRankingEngagement = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?[万亿]?(收藏|点赞)$`)

// hongguoCountValue 把「66.7万」「1.2亿」换算成数值，供派生榜排序使用。
func hongguoCountValue(text string) float64 {
	text = strings.TrimSpace(text)
	for _, suffix := range []string{"收藏", "点赞", "热度"} {
		text = strings.TrimSuffix(text, suffix)
	}
	multiplier := 1.0
	switch {
	case strings.HasSuffix(text, "亿"):
		multiplier, text = 1e8, strings.TrimSuffix(text, "亿")
	case strings.HasSuffix(text, "万"):
		multiplier, text = 1e4, strings.TrimSuffix(text, "万")
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return 0
	}
	return value * multiplier
}

func (d *Downloader) fetchHongguoRankingPage(ctx context.Context, board rankingBoard, page int) (rankingPage, error) {
	ctx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(time.Duration(attempt*attempt) * 300 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return rankingPage{}, ctx.Err()
			}
		}
		base := d.providerBaseURL(sourceHongguo)
		address := base + "/rank/" + board.path
		if page > 1 {
			address += "?page=" + strconv.Itoa(page)
		}
		requestCtx := ctx
		if attempt > 0 {
			requestCtx = context.WithValue(ctx, providerTextNoCacheKey{}, true)
		}
		body, err := d.fetchProviderText(requestCtx, address, base+"/")
		if err != nil {
			return rankingPage{}, err
		}
		result, err := parseHongguoRanking(body, board, page)
		if err == nil {
			return result, nil
		}
		if !errors.Is(err, errHongguoRankingIncomplete) {
			return rankingPage{}, err
		}
		lastErr = err
	}
	return rankingPage{}, lastErr
}

func hongguoRankingURLPage(address string, board rankingBoard) (int, bool) {
	parsed, err := url.Parse(address)
	if err != nil || parsed.User != nil || strings.TrimRight(parsed.Path, "/") != "/rank/"+board.path {
		return 0, false
	}
	if parsed.Host != "" && parsed.Hostname() != "hongguoduanju.com" && parsed.Hostname() != "www.hongguoduanju.com" {
		return 0, false
	}
	value := parsed.Query().Get("page")
	if value == "" {
		return 1, true
	}
	page, err := strconv.Atoi(value)
	return page, err == nil && page >= 1 && page <= 500
}

func hongguoRankingDramaID(address string) string {
	parsed, err := url.Parse(address)
	if err != nil || parsed.User != nil || parsed.Path != "/detail" {
		return ""
	}
	if parsed.Host != "" && parsed.Hostname() != "hongguoduanju.com" && parsed.Hostname() != "www.hongguoduanju.com" {
		return ""
	}
	id := parsed.Query().Get("series_id")
	if !hongguoNumericID.MatchString(id) {
		return ""
	}
	return id
}

func parseHongguoRankingDocument(body string, board rankingBoard, page int, loader map[string]any) (rankingPage, error) {
	if len(body) > 4<<20 {
		return rankingPage{}, errHongguoRankingFormat
	}
	document, err := html.Parse(strings.NewReader(body))
	if err != nil {
		return rankingPage{}, errHongguoRankingIncomplete
	}
	identified := len(loader) > 0
	for _, node := range providerHTMLNodes(document, func(node *html.Node) bool {
		return node.Data == "link" && providerHTMLAttr(node, "rel") == "canonical"
	}) {
		actual, valid := hongguoRankingURLPage(providerHTMLAttr(node, "href"), board)
		if !valid || actual != page {
			return rankingPage{}, errHongguoRankingFormat
		}
		identified = true
	}
	if !identified {
		return rankingPage{}, errHongguoRankingIncomplete
	}
	pagination := providerHTMLNodes(document, func(node *html.Node) bool {
		return node.Data == "nav" && providerHTMLAttr(node, "aria-label") == "榜单分页"
	})
	if len(pagination) != 1 {
		return rankingPage{}, errHongguoRankingIncomplete
	}
	current := providerHTMLNodes(pagination[0], func(node *html.Node) bool {
		return providerHTMLAttr(node, "aria-current") == "page"
	})
	if len(current) != 1 || providerHTMLText(current[0]) != strconv.Itoa(page) {
		return rankingPage{}, errHongguoRankingFormat
	}
	result := rankingPage{Items: []rankingItem{}, UpdatedText: mapString(loader, "updatedText")}
	maximumPage := page
	for _, link := range providerHTMLNodes(pagination[0], func(node *html.Node) bool { return node.Data == "a" }) {
		actual, valid := hongguoRankingURLPage(providerHTMLAttr(link, "href"), board)
		if !valid {
			return rankingPage{}, errHongguoRankingFormat
		}
		if actual > maximumPage {
			maximumPage = actual
		}
		if providerHTMLAttr(link, "rel") == "next" {
			if actual != page+1 {
				return rankingPage{}, errHongguoRankingFormat
			}
			result.HasMore = true
		}
	}
	if !result.HasMore {
		if maximumPage != page {
			return rankingPage{}, errHongguoRankingFormat
		}
		result.TotalPages = page
	}
	if items, found := parseHongguoRankingJSONLD(body, board, page); found {
		result.Items = items
	} else {
		for _, list := range providerHTMLNodes(document, func(node *html.Node) bool {
			return node.Data == "ol" && providerHTMLAttr(node, "aria-label") != ""
		}) {
			articles := providerHTMLNodes(list, func(node *html.Node) bool {
				return node.Data == "article" && strings.HasPrefix(providerHTMLAttr(node, "aria-labelledby"), "rank-title-")
			})
			if len(articles) == 0 {
				continue
			}
			if len(result.Items) != 0 || len(articles) > 20 {
				return rankingPage{}, errHongguoRankingFormat
			}
			for _, article := range articles {
				item, valid := parseHongguoRankingArticle(article)
				if !valid {
					return rankingPage{}, errHongguoRankingIncomplete
				}
				result.Items = append(result.Items, item)
			}
		}
	}
	if len(result.Items) == 0 {
		return rankingPage{}, errHongguoRankingIncomplete
	}
	seen, previous := map[string]bool{}, (page-1)*20
	for _, item := range result.Items {
		if !hongguoNumericID.MatchString(item.Drama.SourceID) || item.Drama.Title == "" || item.Rank <= previous || item.Rank > page*20 || seen[item.Drama.SourceID] {
			return rankingPage{}, errHongguoRankingFormat
		}
		seen[item.Drama.SourceID], previous = true, item.Rank
	}
	if result.HasMore && len(result.Items) != 20 {
		return rankingPage{}, errHongguoRankingIncomplete
	}
	return result, nil
}

func parseHongguoRankingJSONLD(body string, board rankingBoard, page int) ([]rankingItem, bool) {
	for _, match := range rankingJSONLD.FindAllStringSubmatch(body, -1) {
		var value struct {
			Type  string `json:"@type"`
			URL   string `json:"url"`
			Items []struct {
				Position int    `json:"position"`
				Name     string `json:"name"`
				URL      string `json:"url"`
			} `json:"itemListElement"`
		}
		if json.Unmarshal([]byte(match[1]), &value) != nil || value.Type != "ItemList" {
			continue
		}
		actual, valid := hongguoRankingURLPage(value.URL, board)
		if !valid || actual != page || len(value.Items) == 0 || len(value.Items) > 20 {
			continue
		}
		items := make([]rankingItem, 0, len(value.Items))
		for _, row := range value.Items {
			id := hongguoRankingDramaID(row.URL)
			title := strings.TrimSpace(row.Name)
			items = append(items, rankingItem{Rank: row.Position, Drama: Drama{
				ID: providerDramaID(sourceHongguo, id), Source: sourceHongguo, SourceID: id,
				Title: title, Name: title, ChannelName: "红果",
			}})
		}
		return items, true
	}
	return nil, false
}

func parseHongguoRankingArticle(article *html.Node) (rankingItem, bool) {
	label := providerHTMLAttr(article, "aria-labelledby")
	id := strings.TrimPrefix(label, "rank-title-")
	if !hongguoNumericID.MatchString(id) {
		return rankingItem{}, false
	}
	headings := providerHTMLNodes(article, func(node *html.Node) bool {
		return (node.Data == "h2" || node.Data == "h3") && providerHTMLAttr(node, "id") == label
	})
	if len(headings) != 1 || headings[0].Parent == nil || hongguoRankingDramaID(providerHTMLAttr(headings[0].Parent, "href")) != id {
		return rankingItem{}, false
	}
	title := providerHTMLText(headings[0])
	if title == "" || len([]rune(title)) > 200 {
		return rankingItem{}, false
	}
	drama := Drama{ID: providerDramaID(sourceHongguo, id), Source: sourceHongguo, SourceID: id, Title: title, Name: title, ChannelName: "红果"}
	rank := 0
	for _, link := range providerHTMLNodes(article, func(node *html.Node) bool {
		return node.Data == "a" && strings.HasPrefix(providerHTMLAttr(node, "aria-label"), "查看")
	}) {
		if hongguoRankingDramaID(providerHTMLAttr(link, "href")) != id {
			return rankingItem{}, false
		}
		value, err := strconv.Atoi(providerHTMLText(link))
		if err == nil && value > 0 && (rank == 0 || rank == value) {
			rank = value
		}
		for _, image := range providerHTMLNodes(link, func(node *html.Node) bool { return node.Data == "img" }) {
			cover := hongguoCoverAddress(providerHTMLAttr(image, "src"))
			if cover != "" {
				drama.Cover, drama.CoverURL = cover, cover
				break
			}
		}
	}
	collects, likes := "", ""
	for _, node := range providerHTMLNodes(article, func(node *html.Node) bool { return node.Type == html.TextNode }) {
		text := strings.TrimSpace(node.Data)
		if hongguoRankingMetric.MatchString(text) {
			drama.Heat = text
		}
		if strings.HasPrefix(text, "评分") {
			drama.Score = strings.TrimSpace(strings.TrimPrefix(text, "评分"))
		}
		if hongguoRankingEngagement.MatchString(text) {
			if strings.HasSuffix(text, "收藏") {
				collects = text
			} else {
				likes = text
			}
		}
	}
	for _, paragraph := range providerHTMLNodes(article, func(node *html.Node) bool { return node.Data == "p" }) {
		var tags []string
		for child := paragraph.FirstChild; child != nil; child = child.NextSibling {
			if child.Data == "span" && child.FirstChild != nil && child.FirstChild == child.LastChild && child.FirstChild.Type == html.TextNode {
				value := providerHTMLText(child)
				if value != "" && len([]rune(value)) <= 20 && !strings.Contains(value, "热度") {
					tags = append(tags, value)
				}
			}
		}
		if len(tags) > 0 {
			drama.Tags, drama.CategoryName = tags, tags[0]
		} else if paragraph.FirstChild != nil && paragraph.FirstChild == paragraph.LastChild && paragraph.FirstChild.Type == html.TextNode {
			drama.Desc = providerHTMLText(paragraph)
			drama.Intro = drama.Desc
		}
	}
	return rankingItem{Rank: rank, Drama: drama, Metric: drama.Heat, Collects: collects, Likes: likes}, rank > 0
}

// 派生榜抓来源榜的页数。每页 20 条，四个基础榜各抓三页共 180 条，
// 去重后主流题材都能凑满两页。
const hongguoDerivedSourcePages = 3

// hongguoDerivedBoardSize 与基础榜一致，一页 20 条。
const hongguoDerivedBoardSize = 20

// fetchHongguoDerivedRanking 复用基础榜条目做派生榜（口碑榜、收藏榜、题材榜），
// 不额外打接口：来源榜会被 loadRankingPage 缓存，四个基础榜打开过一次后基本零成本。
func (d *Downloader) fetchHongguoDerivedRanking(ctx context.Context, board rankingBoard, page int) (rankingPage, error) {
	if page < 1 {
		page = 1
	}
	pool, err := d.hongguoDerivedPool(ctx, board)
	if err != nil {
		return rankingPage{}, err
	}
	items := hongguoArrangeDerived(board, pool)
	if len(items) == 0 {
		return rankingPage{}, errors.New("红果榜单未提供该维度数据")
	}
	totalPages := (len(items) + hongguoDerivedBoardSize - 1) / hongguoDerivedBoardSize
	if page > totalPages {
		return rankingPage{TotalPages: totalPages}, nil
	}
	start := (page - 1) * hongguoDerivedBoardSize
	end := min(start+hongguoDerivedBoardSize, len(items))
	return rankingPage{Items: items[start:end], HasMore: end < len(items), TotalPages: totalPages}, nil
}

// hongguoDerivedPool 并发抓来源榜的若干页，按剧去重后合成一个候选池。
func (d *Downloader) hongguoDerivedPool(ctx context.Context, board rankingBoard) ([]rankingItem, error) {
	type sourceJob struct {
		board rankingBoard
		page  int
	}
	jobs := make([]sourceJob, 0, len(board.deriveFrom)*hongguoDerivedSourcePages)
	for _, id := range board.deriveFrom {
		source, found := findRankingBoard(id)
		if !found || len(source.deriveFrom) > 0 {
			continue
		}
		for number := 1; number <= hongguoDerivedSourcePages; number++ {
			jobs = append(jobs, sourceJob{board: source, page: number})
		}
	}
	if len(jobs) == 0 {
		return nil, errors.New("红果派生榜缺少数据来源")
	}
	type sourceResult struct {
		items []rankingItem
		err   error
	}
	results := make([]sourceResult, len(jobs))
	var wait sync.WaitGroup
	for index := range jobs {
		wait.Add(1)
		go func(position int) {
			defer wait.Done()
			runSafely("ranking.hongguo", func() {
				loaded, err := d.loadRankingPage(ctx, jobs[position].board, jobs[position].page, false)
				results[position] = sourceResult{items: loaded.Items, err: err}
			})
		}(index)
	}
	wait.Wait()

	pool := make(map[string]rankingItem, len(jobs)*hongguoDerivedBoardSize)
	var firstErr error
	for _, result := range results {
		if result.err != nil {
			if firstErr == nil {
				firstErr = result.err
			}
			continue
		}
		for _, item := range result.items {
			key := item.Drama.SourceID
			if key == "" {
				continue
			}
			if existing, seen := pool[key]; seen {
				pool[key] = hongguoMergeRankingItem(existing, item)
				continue
			}
			pool[key] = item
		}
	}
	if len(pool) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errHongguoRankingIncomplete
	}
	items := make([]rankingItem, 0, len(pool))
	for _, item := range pool {
		items = append(items, item)
	}
	return items, nil
}

// hongguoArrangeDerived 按榜单口径筛选排序，并把序号与展示用的指标列写回条目。
func hongguoArrangeDerived(board rankingBoard, pool []rankingItem) []rankingItem {
	items := make([]rankingItem, 0, len(pool))
	for _, item := range pool {
		switch {
		case board.deriveGenre != "":
			if !hongguoItemHasGenre(item.Drama.Tags, board.deriveGenre) {
				continue
			}
		case board.deriveField == "score":
			if hongguoCountValue(item.Drama.Score) <= 0 {
				continue
			}
		default:
			if hongguoCountValue(item.Collects) <= 0 {
				continue
			}
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(left, right int) bool {
		leftValue, rightValue := hongguoDerivedWeight(board, items[left]), hongguoDerivedWeight(board, items[right])
		if leftValue != rightValue {
			return leftValue > rightValue
		}
		leftHeat, rightHeat := hongguoCountValue(items[left].Drama.Heat), hongguoCountValue(items[right].Drama.Heat)
		if leftHeat != rightHeat {
			return leftHeat > rightHeat
		}
		return items[left].Drama.SourceID < items[right].Drama.SourceID
	})
	for index := range items {
		items[index].Rank = index + 1
		switch board.deriveField {
		case "score":
			items[index].Metric = "评分" + items[index].Drama.Score
		case "collects":
			items[index].Metric = items[index].Collects
		}
	}
	return items
}

// hongguoDerivedWeight 是排序主键：题材榜看热度，口碑榜看评分，收藏榜看收藏数。
func hongguoDerivedWeight(board rankingBoard, item rankingItem) float64 {
	switch board.deriveField {
	case "score":
		return hongguoCountValue(item.Drama.Score)
	case "collects":
		return hongguoCountValue(item.Collects)
	}
	return hongguoCountValue(item.Drama.Heat)
}

// hongguoGenreAliases 把碎片化的标签并到题材榜的取词表上，
// 例如「都市爱情」「都市日常」都算都市，避免同一题材被拆成好几条细标签。
var hongguoGenreAliases = map[string]string{
	"都市爱情": "都市",
	"都市日常": "都市",
	"都市生活": "都市",
	"恋爱":   "爱情",
	"古风爱情": "爱情",
	"现代爱情": "爱情",
	"甜蜜恋爱": "爱情",
	"逆袭翻身": "逆袭",
	"逆风翻盘": "逆袭",
	"打脸反派": "逆袭",
	"修真":   "玄幻",
	"仙侠":   "玄幻",
	"异界":   "玄幻",
	"异能":   "玄幻",
	"系统":   "脑洞",
	"无限流":  "脑洞",
}

// hongguoCanonicalGenre 归一化单个标签，无法作为题材的标签返回空串。
func hongguoCanonicalGenre(tag string) string {
	tag = strings.TrimSpace(tag)
	if tag == "" || len([]rune(tag)) > 8 {
		return ""
	}
	digits := true
	for _, char := range tag {
		if char < '0' || char > '9' {
			digits = false
			break
		}
	}
	if digits {
		return ""
	}
	if alias, found := hongguoGenreAliases[tag]; found {
		return alias
	}
	return tag
}

// hongguoItemHasGenre 判断某部剧的标签里是否有该题材。
func hongguoItemHasGenre(tags []string, genre string) bool {
	for _, tag := range tags {
		if hongguoCanonicalGenre(tag) == genre {
			return true
		}
	}
	return false
}

// hongguoMergeRankingItem 同一部剧在多个榜出现时，把缺的字段补全。
func hongguoMergeRankingItem(base, extra rankingItem) rankingItem {
	if base.Drama.Score == "" {
		base.Drama.Score = extra.Drama.Score
	}
	if base.Metric == "" {
		base.Metric = extra.Metric
	}
	if base.Collects == "" {
		base.Collects = extra.Collects
	}
	if base.Likes == "" {
		base.Likes = extra.Likes
	}
	if base.Drama.Cover == nil {
		base.Drama.Cover, base.Drama.CoverURL = extra.Drama.Cover, extra.Drama.CoverURL
	}
	if base.Drama.Desc == "" {
		base.Drama.Desc, base.Drama.Intro = extra.Drama.Desc, extra.Drama.Intro
	}
	if len(base.Drama.Tags) == 0 {
		base.Drama.Tags = extra.Drama.Tags
	}
	return base
}
