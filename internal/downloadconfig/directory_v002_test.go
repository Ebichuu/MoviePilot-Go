package downloadconfig

import "testing"

func strPtr(v string) *string { return &v }
func intPtr(v int) *int       { return &v }

func TestSelectDownloadDirRespectsPriorityBeforeSpecificity(t *testing.T) {
	t.Parallel()

	general := Directory{
		Name:         strPtr("全部"),
		Priority:     intPtr(0),
		DownloadPath: strPtr("/downloads/all"),
	}
	specific := Directory{
		Name:          strPtr("电视剧"),
		Priority:      intPtr(1),
		MediaType:     strPtr("tv"),
		MediaCategory: strPtr("日番"),
		DownloadPath:  strPtr("/downloads/tv"),
	}

	got, ok := SelectDownloadDir([]Directory{specific, general}, "电视剧", "日番")
	if !ok || got.DownloadPath == nil || *got.DownloadPath != "/downloads/all" {
		t.Fatalf("expected priority 0 general dir, got ok=%v dir=%+v", ok, got)
	}
}

func TestSelectDownloadDirSkipsUnavailableAndPreservesTieOrder(t *testing.T) {
	t.Parallel()

	libraryOnly := Directory{
		Name:        strPtr("仅媒体库"),
		Priority:    intPtr(0),
		LibraryPath: strPtr("/library"),
	}
	wrongType := Directory{
		Name:         strPtr("电影目录"),
		Priority:     intPtr(0),
		MediaType:    strPtr("movie"),
		DownloadPath: strPtr("/downloads/movie"),
	}
	first := Directory{
		Name:         strPtr("未设优先级"),
		DownloadPath: strPtr("/downloads/first"),
	}
	second := Directory{
		Name:         strPtr("显式零优先级"),
		Priority:     intPtr(0),
		MediaType:    strPtr("tv"),
		DownloadPath: strPtr("/downloads/second"),
	}

	got, ok := SelectDownloadDir([]Directory{libraryOnly, wrongType, first, second}, "tv", "")
	if !ok || got.DownloadPath == nil || *got.DownloadPath != "/downloads/first" {
		t.Fatalf("expected first equal-priority valid dir, got ok=%v dir=%+v", ok, got)
	}
}

func TestSelectLocalDownloadDirSkipsHigherPriorityCloudDir(t *testing.T) {
	t.Parallel()

	p1, p2 := 1, 2
	cloudStorage, localStorage := "u115", "local"
	cloudPath, localPath := "/cloud/tv", "/downloads/tv"
	tv := "电视剧"
	dirs := []Directory{
		{Storage: &cloudStorage, DownloadPath: &cloudPath, Priority: &p1, MediaType: &tv},
		{Storage: &localStorage, DownloadPath: &localPath, Priority: &p2, MediaType: &tv},
	}

	_, gotPath, ok := SelectLocalDownloadDir(dirs, "电视剧", "")
	if !ok || gotPath != "/downloads/tv" {
		t.Fatalf("SelectLocalDownloadDir() = (%q, %v), want (/downloads/tv, true)", gotPath, ok)
	}
}
