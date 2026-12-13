package defs_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/site"
	"github.com/moviepilot-go/moviepilot-go/internal/site/custom"
	"github.com/moviepilot-go/moviepilot-go/internal/site/defs"
	"github.com/moviepilot-go/moviepilot-go/internal/site/engine"
)

var expectedAppendixHosts = map[int]string{
	1:   "iptorrents.com",
	2:   "www.torrentleech.cc",
	3:   "exoticaz.to",
	4:   "filelist.io",
	5:   "springsunday.net",
	6:   "bt.byr.cn",
	7:   "hd-torrents.org",
	8:   "brokenstones.is",
	9:   "u2.dmhy.org",
	10:  "www.myanonamouse.net",
	11:  "totheglory.im",
	12:  "hudbt.hust.edu.cn",
	13:  "pt.sjtu.edu.cn",
	14:  "hdcity.city",
	15:  "et8.org",
	16:  "jpopsuki.eu",
	17:  "open.cd",
	18:  "tjupt.org",
	19:  "www.empornium.sx",
	20:  "pt.eastgame.org",
	21:  "www.hitpt.com",
	22:  "discfan.net",
	23:  "kp.m-team.cc",
	24:  "animez.to",
	25:  "pt.btschool.club",
	26:  "pt.keepfrds.com",
	27:  "hdwing.org",
	28:  "hdsky.me",
	29:  "alpharatio.cc",
	30:  "hdtime.org",
	31:  "nanyangpt.com",
	32:  "hdhome.org",
	33:  "nebulance.io",
	34:  "pt.hdupt.com",
	35:  "hdarea.club",
	36:  "ptchdbits.co",
	37:  "redacted.sh",
	38:  "ourbits.club",
	39:  "orpheus.network",
	40:  "anthelion.me",
	41:  "pthome.net",
	42:  "pterclub.net",
	43:  "www.nicept.net",
	44:  "52pt.site",
	45:  "dicmusic.com",
	46:  "pt.itzmx.com",
	47:  "ptsbao.club",
	48:  "www.oshen.win",
	49:  "milkie.cc",
	50:  "pt.soulvoice.club",
	51:  "1ptba.com",
	52:  "www.uhddolby.com",
	53:  "www.pttime.org",
	54:  "aither.cc",
	55:  "www.haidan.cc",
	56:  "hdfans.org",
	57:  "www.dragonhd.xyz",
	58:  "www.htpt.cc",
	59:  "ultrahd.net",
	60:  "happyfappy.net",
	61:  "greatposterwall.com",
	62:  "audiences.me",
	63:  "pt.gtkpw.xyz",
	64:  "hawke.uno",
	65:  "piggo.me",
	66:  "pt.0ff.cc",
	67:  "carpt.net",
	68:  "hdvideo.top",
	69:  "kamept.com",
	70:  "wintersakura.net",
	71:  "lst.gg",
	72:  "azusa.wiki",
	73:  "hhanclub.net",
	74:  "monikadesign.uk",
	75:  "zmpt.cc",
	76:  "xingtan.one",
	77:  "cyanbug.net",
	78:  "zhuque.in",
	79:  "kufei.org",
	80:  "pt.tu88.men",
	81:  "ubits.club",
	82:  "mua.xloli.cc",
	83:  "www.gamegamept.com",
	84:  "www.okpt.net",
	85:  "fappaizuri.me",
	86:  "rousi.pro",
	87:  "pandapt.net",
	88:  "bitporn.eu",
	89:  "star-space.net",
	90:  "pt.hdclone.top",
	91:  "ptcafe.club",
	92:  "our.kelu.one",
	93:  "www.hdkyl.in",
	94:  "pt.agsvpt.cn",
	95:  "www.qingwapt.com",
	96:  "crabpt.vip",
	97:  "web.yemapt.org",
	98:  "hdbao.cc",
	99:  "www.ptzone.xyz",
	100: "njtupt.top",
	101: "ptlgs.org",
	102: "sunnypt.top",
	103: "pt.xingyungept.org",
	104: "cspt.top",
	105: "sewerpt.com",
	106: "lemonhd.net",
	107: "bilibili.download",
	108: "playlet.cc",
	109: "generation-free.org",
	110: "www.tokyo-manga.top",
	111: "pt.tey.cc",
	112: "www.ptskit.org",
	113: "longpt.org",
	114: "pt.aling.de",
	115: "duckboobee.org",
	116: "pt.lajidui.top",
	117: "13city.org",
	118: "pt.mypt.cc",
	119: "si-qi.xyz",
	120: "cangbao.ge",
	121: "tracker.novahd.top",
	122: "pt.luckpt.de",
	123: "sbpt.link",
	124: "ptfans.cc",
	125: "www.hxpt.org",
	126: "pt.muxuege.org",
	127: "naturept.top",
	128: "dubhe.site",
	129: "clearjav.com",
	130: "xingwan.cc",
	131: "www.tangpt.top",
	132: "p.t-baozi.cc",
	133: "dstudio.me",
	134: "www.musopia.vip",
	135: "pt.vclib.online",
	136: "pt.daxiangjiao.org",
	137: "xdypt.vip",
	138: "www.colapt.com",
	139: "pt.yinghuapt.top",
}

func TestBuiltin139DefinitionsStaticCheck(t *testing.T) {
	reg := custom.NewDefaultRegistry()
	cat, err := defs.LoadWithValidator("", nil, reg)
	if err != nil {
		t.Fatalf("defs.LoadWithValidator failed: %v", err)
	}
	if inv := cat.Invalid(); len(inv) > 0 {
		t.Fatalf("builtin definitions have invalid files: %+v", inv)
	}
	all := cat.All()
	if len(all) != 139 {
		t.Fatalf("expected 139 builtin definitions, got %d", len(all))
	}

	seenIDs := make(map[int]string, 139)
	seenKeys := make(map[string]int, 139)
	seenPrimaryHosts := make(map[string]int, 139)

	for _, d := range all {
		if prev, dup := seenIDs[d.ID]; dup {
			t.Errorf("duplicate site id %d in %s and %s", d.ID, prev, d.FileName)
		}
		seenIDs[d.ID] = d.FileName

		expectedFile := fmt.Sprintf("%04d-%s.yaml", d.ID, d.Key)
		if d.FileName != expectedFile {
			t.Errorf("site %d filename %q does not match expected %q", d.ID, d.FileName, expectedFile)
		}

		if prevID, dup := seenKeys[strings.ToLower(d.Key)]; dup {
			t.Errorf("duplicate key %q for site %d and %d", d.Key, prevID, d.ID)
		}
		seenKeys[strings.ToLower(d.Key)] = d.ID

		if strings.TrimSpace(d.Name) == "" || strings.TrimSpace(d.Schema) == "" || len(d.URLs) == 0 {
			t.Errorf("site %d (%s) missing required fields", d.ID, d.Key)
		}
		if d.Source.License == "" {
			t.Errorf("site %d (%s) missing source license", d.ID, d.Key)
		}
		for _, u := range append(append([]string(nil), d.URLs...), d.LegacyURLs...) {
			if strings.Contains(strings.ToLower(u), "uggc") {
				t.Errorf("site %d (%s) still contains undecoded ROT13 URL: %s", d.ID, d.Key, u)
			}
		}

		primaryHost := defs.NormalizeHost(d.PrimaryURL())
		expectedHost, ok := expectedAppendixHosts[d.ID]
		if !ok {
			t.Errorf("site id %d not in appendix 1..139", d.ID)
		} else if primaryHost != expectedHost {
			t.Errorf("site %d primary host %q != appendix %q", d.ID, primaryHost, expectedHost)
		}
		bareHost := strings.TrimPrefix(primaryHost, "www.")
		if prevID, dup := seenPrimaryHosts[bareHost]; dup {
			t.Errorf("duplicate primary host %q for site %d and %d", bareHost, prevID, d.ID)
		}
		seenPrimaryHosts[bareHost] = d.ID

		if !reg.HasSchema(d.Schema) {
			t.Errorf("site %d (%s) uses unregistered schema %q", d.ID, d.Key, d.Schema)
		}
		if _, ok := reg.Resolve(d); !ok {
			t.Errorf("site %d (%s) failed driver resolution", d.ID, d.Key)
		}

		checkSelectors(t, d)
	}

	for id := 1; id <= 139; id++ {
		if _, ok := cat.ByID(id); !ok {
			t.Errorf("missing appendix site id %d", id)
		}
	}
}

func checkSelectors(t *testing.T, d site.Definition) {
	t.Helper()
	validateField := func(scope string, f site.FieldSelector) {
		for _, s := range f.Selector {
			if err := engine.ValidateSelector(s); err != nil {
				t.Errorf("site %d (%s) %s invalid selector: %v", d.ID, d.Key, scope, err)
			}
		}
		for _, flt := range f.Filters {
			if !engine.KnownFilter(flt.Name) {
				t.Errorf("site %d (%s) %s unknown filter %q", d.ID, d.Key, scope, flt.Name)
			}
		}
	}
	if d.Search != nil {
		if d.Search.RowsSelector != "" {
			if err := engine.ValidateSelector(d.Search.RowsSelector); err != nil {
				t.Errorf("site %d (%s) rows_selector invalid: %v", d.ID, d.Key, err)
			}
		}
		for name, fs := range d.Search.Selectors {
			validateField("search."+name, fs)
		}
		for _, tag := range d.Search.Tags {
			for _, s := range tag.Selector {
				if err := engine.ValidateSelector(s); err != nil {
					t.Errorf("site %d (%s) tag %s invalid selector: %v", d.ID, d.Key, tag.Name, err)
				}
			}
		}
	}
	if d.Detail != nil {
		for name, fs := range d.Detail.Selectors {
			validateField("detail."+name, fs)
		}
	}
	if d.UserInfo != nil {
		for name, fs := range d.UserInfo.Selectors {
			validateField("user_info."+name, fs)
		}
		for _, step := range d.UserInfo.Process {
			for name, fs := range step.Selectors {
				validateField("user_info.process."+name, fs)
			}
		}
	}
}
