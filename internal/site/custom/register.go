package custom

import (
	"github.com/moviepilot-go/moviepilot-go/internal/site/schemas"
)

// RegisterAll 将全部专门站点驱动注册到架构驱动注册表中。
func RegisterAll(reg *schemas.Registry) {
	if reg == nil {
		return
	}
	reg.RegisterCustom("mteam", 23, &MTeamDriver{})
	reg.RegisterCustom("totheglory", 11, &TTGDriver{})
	reg.RegisterCustom("hhanclub", 73, &HHanClubDriver{})
	reg.RegisterCustom("hddolby", 52, &HDDolbyDriver{})
	reg.RegisterCustom("haidan", 55, &HaiDanDriver{})
	reg.RegisterCustom("hdwing", 27, &HDWinGDriver{})
	reg.RegisterCustom("rousi", 86, &RousiDriver{})
	reg.RegisterCustom("yemapt", 97, &YemaDriver{})
	reg.RegisterCustom("sunnypt", 102, &SunnyPTDriver{})
	reg.RegisterCustom("zhuque", 78, &ZhuqueDriver{})
	reg.RegisterCustom("torrentleech", 2, &TorrentLeechDriver{})
	reg.RegisterCustom("colapt", 138, &ColaDriver{})
	reg.RegisterCustom("mikan", 0, &MikanDriver{})
}

// NewDefaultRegistry 返回同时包含架构模板和所有专门站点代码的完整注册表。
func NewDefaultRegistry() *schemas.Registry {
	reg := schemas.NewRegistry()
	RegisterAll(reg)
	return reg
}
