package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func taoguoFixturePacks(t *testing.T) string {
	t.Helper()
	packs := []map[string]any{
		{
			"episode_info": map[string]any{"episode_id": 1, "seq": 1, "title": "第1集"},
			"video_info": map[string]any{
				"video_model_json": `{"video_list":[{"video_1":{"main_url":"https://cdn.example.cn/1.mp4"}}]}`,
			},
		},
		{
			"episode_info": map[string]any{"episode_id": 2, "seq": 2, "title": "第2集"},
			"video_info": map[string]any{
				"video_model_json": `{"video_list":[{"video_2":{"main_url":"https://cdn.example.cn/2.mp4"}}]}`,
			},
		},
	}
	encoded, err := json.Marshal(packs)
	if err != nil {
		t.Fatalf("marshal episode packs: %v", err)
	}
	return string(encoded)
}

func TestDuanjuTaoguoParsesCatalogSearchAndDetail(t *testing.T) {
	d, server := duanjuFixtureDownloader(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/video/mgSdkVideo/tag":
			var payload map[string]any
			_ = json.NewDecoder(request.Body).Decode(&payload)
			stamp := duanjuFindString(map[string]any{"timeStamp": payload["timeStamp"]}, "timeStamp")
			expected := duanjuMD5(taoguoSignSecret + stamp)
			if duanjuFindString(map[string]any{"apiToken": payload["apiToken"]}, "apiToken") != expected {
				t.Errorf("taoguo apiToken is wrong: %v", payload["apiToken"])
			}
			if duanjuFindString(map[string]any{"publicKey": payload["publicKey"]}, "publicKey") != taoguoPublicKey {
				t.Errorf("taoguo publicKey is wrong: %v", payload["publicKey"])
			}
			_, _ = writer.Write([]byte(`{"success":true,"code":200,"data":{"pageNum":1,"pageSize":20,"pages":2,"total":21,"list":[{"series_id":"7331217402820198953","series_name":"云间暖阳爱绝期","intro":"闪婚甜宠","tags":"爱情,都市,甜宠","seq_count":2,"update_status":2,"is_charge":false,"covers":[{"url":"https://p.example.cn/a.jpg"}]}]}}`))
		case "/video/mgSdkVideo/search":
			_, _ = writer.Write([]byte(`{"success":true,"code":200,"data":{"series_info":[{"series_id":"7274162183402062391","series_name":"合约恋爱","tags":"喜剧,爱情","seq_count":12,"update_status":1}]}}`))
		case "/aweme/open/export_sdk/series/detail":
			if request.Header.Get("access-token") != "fixture-token" {
				t.Errorf("taoguo detail did not send the access token")
			}
			if got := request.URL.Query().Get("series_id"); got != "7331217402820198953" {
				t.Errorf("taoguo detail series_id is wrong: %q", got)
			}
			response, err := json.Marshal(map[string]any{
				"err_no":   0,
				"err_tips": "success",
				"data": map[string]any{
					"open_album_info": map[string]any{
						"album_info": map[string]any{
							"album_id":   7331217402820198953,
							"title":      "云间暖阳爱绝期",
							"seqs_count": 2,
							"cover_info_list": []any{
								map[string]any{"url": "https://p.example.cn/a.jpg"},
							},
						},
					},
					"episode_pack_str": taoguoFixturePacks(t),
				},
			})
			if err != nil {
				t.Fatalf("marshal detail response: %v", err)
			}
			_, _ = writer.Write(response)
		default:
			http.NotFound(writer, request)
		}
	})
	d.providerHosts[sourceTaoguo] = server.URL

	items, more, err := d.fetchTaoguoCatalogPage(context.Background(), 1, "")
	if err != nil || len(items) != 1 || !more {
		t.Fatalf("taoguo catalog failed: %+v more=%v err=%v", items, more, err)
	}
	if items[0].ID != "taoguo:7331217402820198953" || items[0].Source != sourceTaoguo {
		t.Fatalf("taoguo catalog identity is wrong: %+v", items[0])
	}
	if items[0].DisplayTitle() != "云间暖阳爱绝期" || items[0].ReleaseStatus != "finished" {
		t.Fatalf("taoguo catalog metadata is wrong: %+v", items[0])
	}
	if items[0].Cover == nil {
		t.Fatalf("taoguo catalog cover is missing: %+v", items[0])
	}

	found, err := d.searchTaoguo(context.Background(), "恋爱")
	if err != nil || len(found) != 1 || found[0].ID != "taoguo:7274162183402062391" {
		t.Fatalf("taoguo search failed: %+v err=%v", found, err)
	}

	token := taoguoTokenState{AccessToken: "fixture-token", AppID: taoguoAppID}
	encoded, err := json.Marshal(token)
	if err != nil {
		t.Fatalf("marshal token: %v", err)
	}
	if err := os.WriteFile(filepath.Join(d.cfg.dataDir, taoguoTokenFile), encoded, 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	previous := taoguoOpenBaseURL
	taoguoOpenBaseURL = server.URL
	t.Cleanup(func() { taoguoOpenBaseURL = previous })

	drama, chapters, err := d.fetchTaoguoDetail(context.Background(), "7331217402820198953")
	if err != nil || len(chapters) != 2 {
		t.Fatalf("taoguo detail failed: %+v err=%v", chapters, err)
	}
	if drama.DisplayTitle() != "云间暖阳爱绝期" {
		t.Fatalf("taoguo detail title is wrong: %+v", drama)
	}
	if chapters[0].ID != "taoguo:7331217402820198953:1" || chapters[0].VideoURL != "https://cdn.example.cn/1.mp4" {
		t.Fatalf("taoguo chapter is wrong: %+v", chapters[0])
	}
	if chapters[0].EpisodeString(1) != "1" {
		t.Fatalf("taoguo episode number is wrong: %q", chapters[0].EpisodeString(1))
	}

	media, err := d.resolveTaoguoMedia(context.Background(), Task{Chapter: chapters[0], DramaID: drama.ID})
	if err != nil || !strings.Contains(media.URL, "cdn.example.cn/1.mp4") {
		t.Fatalf("taoguo media resolve failed: %+v err=%v", media, err)
	}
}

func TestDuanjuTaoguoDetailRequiresToken(t *testing.T) {
	d, _ := duanjuFixtureDownloader(t, func(writer http.ResponseWriter, request *http.Request) {
		http.NotFound(writer, request)
	})
	if _, _, err := d.fetchTaoguoDetail(context.Background(), "1"); err == nil {
		t.Fatal("taoguo detail should fail without an access token")
	} else if !strings.Contains(err.Error(), "taoguo-token.json") {
		t.Fatalf("taoguo detail error should mention the token file, got %v", err)
	}
}

func taoguoWriteToken(t *testing.T, d *Downloader, entry taoguoTokenState) {
	t.Helper()
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal token: %v", err)
	}
	if err := os.WriteFile(filepath.Join(d.cfg.dataDir, taoguoTokenFile), encoded, 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
}

func TestDuanjuTaoguoRefreshesTokenFromRefreshToken(t *testing.T) {
	d, server := duanjuFixtureDownloader(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path != "/oauth/refresh_token/" {
			http.NotFound(writer, request)
			return
		}
		_ = request.ParseForm()
		if request.Form.Get("grant_type") != "refresh_token" || request.Form.Get("refresh_token") != "old-refresh" {
			t.Errorf("taoguo refresh form is wrong: %v", request.Form)
		}
		if request.Form.Get("client_key") != taoguoClientKey {
			t.Errorf("taoguo refresh client_key is wrong: %v", request.Form.Get("client_key"))
		}
		_, _ = writer.Write([]byte(`{"data":{"access_token":"fresh-access","refresh_token":"fresh-refresh","open_id":"open-1"},"message":"success"}`))
	})
	previous := taoguoOauthURL
	taoguoOauthURL = server.URL
	t.Cleanup(func() { taoguoOauthURL = previous })

	taoguoWriteToken(t, d, taoguoTokenState{RefreshToken: "old-refresh"})
	token, appID, err := d.taoguoAccessToken(context.Background())
	if err != nil || token != "fresh-access" || appID != taoguoAppID {
		t.Fatalf("taoguo refresh failed: token=%q appId=%q err=%v", token, appID, err)
	}
	stored, ok := d.loadTaoguoToken()
	if !ok || stored.AccessToken != "fresh-access" || stored.RefreshToken != "fresh-refresh" {
		t.Fatalf("taoguo refreshed token was not persisted: %+v", stored)
	}
}

func TestNativeSourceTokenHandlesTaoguoToken(t *testing.T) {
	engine := sourceFixtureEngine(t, func(request *http.Request) (*http.Response, error) {
		return nil, errors.New("network forbidden")
	})
	statusOf := func(value any) nativeSourceTokenStatus {
		t.Helper()
		status, ok := value.(nativeSourceTokenStatus)
		if !ok {
			t.Fatalf("unexpected token status type %T", value)
		}
		return status
	}

	initial, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceTaoguo, Command: "status"})
	if err != nil || statusOf(initial).Configured {
		t.Fatalf("taoguo token should start unconfigured: %+v err=%v", initial, err)
	}

	saved, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceTaoguo, Command: "save", Token: "plain-token"})
	if err != nil {
		t.Fatalf("save taoguo token failed: %v", err)
	}
	status := statusOf(saved)
	if !status.Configured || !status.HasAccess || status.HasRefresh || status.AppID != "" {
		t.Fatalf("saved taoguo token status is wrong: %+v", status)
	}

	jsonSaved, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceTaoguo, Command: "save", Token: `{"data":{"access_token":"a1","refresh_token":"r1","open_id":"o1"}}`})
	if err != nil {
		t.Fatalf("save taoguo json token failed: %v", err)
	}
	if status := statusOf(jsonSaved); !status.HasAccess || !status.HasRefresh {
		t.Fatalf("json token was not parsed: %+v", status)
	}

	if _, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceTaoguo, Command: "save", Token: "  "}); err == nil {
		t.Fatal("empty taoguo token should be rejected")
	}
	if _, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceMaoguo, Command: "status"}); err == nil {
		t.Fatal("non-taoguo source should reject token operations")
	}

	cleared, err := engine.sourceToken(nativeInput{Action: "sourceToken", Source: sourceTaoguo, Command: "clear"})
	if err != nil || statusOf(cleared).Configured {
		t.Fatalf("clear taoguo token failed: %+v err=%v", cleared, err)
	}
}

func TestDuanjuTaoguoExchangesAuthorizationCode(t *testing.T) {
	d, server := duanjuFixtureDownloader(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path != "/oauth/access_token/" {
			http.NotFound(writer, request)
			return
		}
		_ = request.ParseForm()
		if request.Form.Get("grant_type") != "authorization_code" || request.Form.Get("code") != "auth-code" {
			t.Errorf("taoguo code exchange form is wrong: %v", request.Form)
		}
		_, _ = writer.Write([]byte(`{"data":{"access_token":"code-access","refresh_token":"code-refresh"},"message":"success"}`))
	})
	previous := taoguoOauthURL
	taoguoOauthURL = server.URL
	t.Cleanup(func() { taoguoOauthURL = previous })

	taoguoWriteToken(t, d, taoguoTokenState{AuthorizationCode: "auth-code"})
	token, _, err := d.taoguoAccessToken(context.Background())
	if err != nil || token != "code-access" {
		t.Fatalf("taoguo code exchange failed: token=%q err=%v", token, err)
	}
	stored, ok := d.loadTaoguoToken()
	if !ok || stored.RefreshToken != "code-refresh" {
		t.Fatalf("taoguo exchanged token was not persisted: %+v", stored)
	}
}
