package metadata

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDoubanCelebrityUnmarshalsStringAndObjectArrays(t *testing.T) {
	t.Parallel()

	raw := `{
		"id": "1292052",
		"type": "movie",
		"title": "肖申克的救赎",
		"year": "1994",
		"directors": ["弗兰克·德拉邦特"],
		"actors": ["蒂姆·罗宾斯", {"id": "1054534", "name": "摩根·弗里曼", "roles": ["演员"]}]
	}`
	var subject doubanSubject
	if err := json.Unmarshal([]byte(raw), &subject); err != nil {
		t.Fatalf("unmarshal doubanSubject with string directors/actors failed: %v", err)
	}
	item := subject.media("movie")
	if len(item.Directors) != 1 || item.Directors[0].Name != "弗兰克·德拉邦特" {
		t.Fatalf("Directors = %+v, want [弗兰克·德拉邦特]", item.Directors)
	}
	if len(item.Actors) != 2 || item.Actors[0].Name != "蒂姆·罗宾斯" || item.Actors[1].Name != "摩根·弗里曼" || item.Actors[1].ID != "1054534" {
		t.Fatalf("Actors = %+v", item.Actors)
	}
}

func TestDoubanCollectionHandlesStringDirectors(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"subject_collection_items": [
				{
					"id": "36000001",
					"type": "movie",
					"title": "测试热映电影",
					"year": "2026",
					"directors": ["测试导演"],
					"actors": ["演员甲", "演员乙"],
					"rating": {"value": 8.4, "count": 1000}
				}
			]
		}`))
	}))
	defer srv.Close()

	httpClient, err := NewHTTPClient(2, 5*time.Second, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	douban := NewDouban(httpClient, srv.URL, "test-key", "test-secret")
	discover := NewDiscover(nil, douban, nil, nil)
	items, err := discover.DoubanCollection(context.Background(), "movie_showing", 1, 5)
	if err != nil {
		t.Fatalf("DoubanCollection failed: %v", err)
	}
	if len(items) != 1 || items[0].Title != "测试热映电影" || len(items[0].Directors) != 1 || items[0].Directors[0].Name != "测试导演" {
		t.Fatalf("DoubanCollection items = %+v", items)
	}
}
