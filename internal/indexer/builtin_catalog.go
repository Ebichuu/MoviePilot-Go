package indexer

// BuiltinSiteCatalog 提供开箱即用的内置 PT 与公开站点定义目录，覆盖全部主流 V2 站点架构与域名映射。
// 数据库中用户自定义的站点配置始终优先于内置目录；内置目录作为 CookieCloud 自动匹配与站点分类查询的兜底定义。
func BuiltinSiteCatalog() []SiteDirectoryEntry {
	nexusDefaultCat := map[string]any{
		"movie": []map[string]any{
			{"id": "401", "cat": "Movies", "desc": "电影"},
		},
		"tv": []map[string]any{
			{"id": "402", "cat": "TV", "desc": "电视剧"},
			{"id": "403", "cat": "TV/Variety", "desc": "综艺"},
			{"id": "404", "cat": "TV/Documentary", "desc": "纪录片"},
			{"id": "405", "cat": "TV/Anime", "desc": "动漫"},
		},
	}

	makeEntry := func(name, domain, adapter string, public bool, extDomains []string, cat any) SiteDirectoryEntry {
		if cat == nil {
			cat = nexusDefaultCat
		}
		cfg := map[string]any{
			"domain":      domain,
			"adapter":     adapter,
			"public":      public,
			"ext_domains": extDomains,
			"category":    cat,
		}
		return SiteDirectoryEntry{
			Name:       name,
			Domain:     domain,
			Adapter:    adapter,
			ExtDomains: extDomains,
			Public:     public,
			Category:   cat,
			Config:     cfg,
		}
	}

	return []SiteDirectoryEntry{
		// 专用适配器站点（MTorrent / HDDolby / HaiDan / Rousi / SunnyPT / TNode / Yema / TorrentLeech）
		makeEntry("M-Team - TP", "kp.m-team.cc", "mtorrent", false, []string{"m-team.cc", "xp.m-team.io", "api.m-team.cc", "pt.m-team.cc"}, map[string]any{
			"movie": []map[string]any{
				{"id": "401", "cat": "Movies/SD", "desc": "Movie(电影)/SD"},
				{"id": "419", "cat": "Movies/HD", "desc": "Movie(电影)/HD"},
				{"id": "420", "cat": "Movies/DVD", "desc": "Movie(电影)/DVDiSo"},
				{"id": "421", "cat": "Movies/BluRay", "desc": "Movie(电影)/Blu-Ray"},
				{"id": "439", "cat": "Movies/Remux", "desc": "Movie(电影)/Remux"},
			},
			"tv": []map[string]any{
				{"id": "403", "cat": "TV/SD", "desc": "TV Series(影剧/综艺)/SD"},
				{"id": "402", "cat": "TV/HD", "desc": "TV Series(影剧/综艺)/HD"},
				{"id": "435", "cat": "TV/DVD", "desc": "TV Series(影剧/综艺)/DVDiSo"},
				{"id": "438", "cat": "TV/BluRay", "desc": "TV Series(影剧/综艺)/BD"},
				{"id": "405", "cat": "TV/Anime", "desc": "Anime(动画)"},
			},
		}),
		makeEntry("Cola", "www.colapt.com", "mtorrent", false, []string{"colapt.com", "api.colapt.com"}, nil),
		makeEntry("HDDolby", "www.uhddolby.com", "hddolby", false, []string{"uhddolby.com", "www.hddolby.com", "hddolby.com"}, nil),
		makeEntry("HaiDan", "www.haidan.video", "haidan", false, []string{"haidan.video"}, nil),
		makeEntry("Rousi", "rousi.zip", "rousi", false, []string{"rousi.pro"}, nil),
		makeEntry("SunnyPT", "sunnypt.top", "sunnypt", false, nil, nil),
		makeEntry("ZhuQue", "zhuque.in", "tnode", false, nil, nil),
		makeEntry("YemaPT", "www.yemapt.org", "yema", false, []string{"yemapt.org"}, nil),
		makeEntry("TorrentLeech", "www.torrentleech.org", "torrentleech", false, []string{"torrentleech.org"}, nil),

		// 主流中文 NexusPHP 及衍生站点
		makeEntry("Audiences", "audiences.me", "nexusphp", false, nil, nil),
		makeEntry("HHAnClub", "hhanclub.top", "nexusphp", false, nil, nil),
		makeEntry("HDChina", "hdchina.org", "nexusphp", false, []string{"hdwing.org"}, nil),
		makeEntry("CHDBits", "ptchdbits.co", "nexusphp", false, []string{"chdbits.co"}, nil),
		makeEntry("HDSky", "hdsky.me", "nexusphp", false, nil, nil),
		makeEntry("OurBits", "ourbits.club", "nexusphp", false, nil, nil),
		makeEntry("SpringSunday", "springsunday.net", "nexusphp", false, nil, nil),
		makeEntry("PterClub", "pterclub.com", "nexusphp", false, []string{"pterclub.net"}, nil),
		makeEntry("StarSpace", "star-space.net", "nexusphp", false, nil, nil),
		makeEntry("TTG", "totheglory.im", "nexusphp", false, nil, nil),
		makeEntry("KeepFRDS", "pt.keepfrds.com", "nexusphp", false, nil, nil),
		makeEntry("LemonHD", "lemonhd.org", "nexusphp", false, nil, nil),
		makeEntry("UBits", "ubits.club", "nexusphp", false, nil, nil),
		makeEntry("ZMPT", "zmpt.cc", "nexusphp", false, nil, nil),
		makeEntry("HDFans", "hdfans.org", "nexusphp", false, nil, nil),
		makeEntry("HDHome", "hdhome.org", "nexusphp", false, nil, nil),
		makeEntry("HDArea", "hdarea.club", "nexusphp", false, []string{"www.hdarea.co"}, nil),
		makeEntry("HDTime", "hdtime.org", "nexusphp", false, nil, nil),
		makeEntry("HDZone", "hdzone.me", "nexusphp", false, nil, nil),
		makeEntry("SoulVoice", "pt.soulvoice.club", "nexusphp", false, nil, nil),
		makeEntry("PigGo", "piggo.me", "nexusphp", false, nil, nil),
		makeEntry("RedLeaves", "leaves.red", "nexusphp", false, []string{"redleaves.org"}, nil),
		makeEntry("NicePT", "www.nicept.net", "nexusphp", false, []string{"nicept.net"}, nil),
		makeEntry("OpenCD", "open.cd", "nexusphp", false, nil, nil),
		makeEntry("DiscFan", "discfan.net", "nexusphp", false, nil, nil),
		makeEntry("BTSchool", "pt.btschool.club", "nexusphp", false, nil, nil),
		makeEntry("TJUPT", "tjupt.org", "nexusphp", false, nil, nil),
		makeEntry("BYRBT", "byr.pt", "nexusphp", false, nil, nil),
		makeEntry("NPUPT", "npupt.com", "nexusphp", false, nil, nil),
		makeEntry("BeiTai", "www.beitai.pt", "nexusphp", false, []string{"beitai.pt"}, nil),
		makeEntry("PTTime", "www.pttime.org", "nexusphp", false, []string{"pttime.org"}, nil),
		makeEntry("1PTBA", "1ptba.com", "nexusphp", false, nil, nil),
		makeEntry("HDUPT", "pt.hdupt.com", "nexusphp", false, nil, nil),
		makeEntry("HaresClub", "club.hares.top", "nexusphp", false, nil, nil),
		makeEntry("AgsvPT", "www.agsvpt.com", "nexusphp", false, []string{"agsvpt.com"}, nil),
		makeEntry("QingWaPT", "www.qingwapt.com", "nexusphp", false, []string{"qingwapt.com"}, nil),
		makeEntry("PandaPT", "pandapt.net", "nexusphp", false, nil, nil),
		makeEntry("CarPT", "carpt.net", "nexusphp", false, nil, nil),
		makeEntry("KamePT", "kamept.com", "nexusphp", false, nil, nil),
		makeEntry("CyanBug", "cyanbug.net", "nexusphp", false, nil, nil),
		makeEntry("BitPT", "bitpt.cn", "nexusphp", false, nil, nil),
		makeEntry("Zhixing", "zhixing.bjtu.edu.cn", "nexusphp", false, nil, nil),
		makeEntry("HDVideo", "hdvideo.one", "nexusphp", false, nil, nil),
		makeEntry("PTLGS", "ptlgs.org", "nexusphp", false, nil, nil),
		makeEntry("OKPT", "www.okpt.net", "nexusphp", false, []string{"okpt.net"}, nil),
		makeEntry("PTHome", "pthome.net", "nexusphp", false, nil, nil),
		makeEntry("JoyHD", "www.joyhd.net", "nexusphp", false, []string{"joyhd.net"}, nil),
		makeEntry("ToSky", "t.tosky.club", "nexusphp", false, nil, nil),
		makeEntry("icc2022", "www.icc2022.com", "nexusphp", false, []string{"icc2022.com"}, nil),
		makeEntry("WinterSakura", "wintersakura.net", "nexusphp", false, nil, nil),
		makeEntry("CrabPT", "crabpt.vip", "nexusphp", false, nil, nil),

		// 国际主流 PT 站点（IPTorrents / FileList / Gazelle / Unit3d）
		makeEntry("IPTorrents", "iptorrents.com", "nexusphp", false, []string{"ipt.cool"}, nil),
		makeEntry("FileList", "filelist.io", "nexusphp", false, nil, nil),
		makeEntry("Redacted", "redacted.sh", "nexusphp", false, []string{"redacted.ch"}, nil),
		makeEntry("Orpheus", "orpheus.network", "nexusphp", false, nil, nil),
		makeEntry("Blutopia", "blutopia.cc", "nexusphp", false, nil, nil),
		makeEntry("Aither", "aither.cc", "nexusphp", false, nil, nil),
		makeEntry("PrivateHD", "privatehd.to", "nexusphp", false, nil, nil),
		makeEntry("AvistaZ", "avistaz.to", "nexusphp", false, nil, nil),
		makeEntry("CinemaZ", "cinemaz.to", "nexusphp", false, nil, nil),

		// 公开资源站点
		makeEntry("Nyaa", "nyaa.si", "rss", true, nil, nil),
		makeEntry("Mikan", "mikanani.me", "rss", true, []string{"mikanime.tv"}, nil),
		makeEntry("DMHY", "share.dmhy.org", "rss", true, nil, nil),
		makeEntry("EZTV", "eztvx.to", "rss", true, []string{"eztv.re"}, nil),
		makeEntry("YTS", "yts.mx", "rss", true, nil, nil),
		makeEntry("1337x", "1337x.to", "rss", true, nil, nil),
	}
}
