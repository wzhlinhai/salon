// Package buildinfo 提供二进制构建元数据（版本号、Git 提交、构建时间和 Go 版本），
// 支持通过 -ldflags 注入，未注入时回退读取 Go 内置的 runtime/debug.ReadBuildInfo。
package buildinfo

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// 以下构建变量由发布脚本通过 -ldflags "-X .../buildinfo.Version=..." 注入。
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

// BuildInfo 描述当前后端二进制的构建版本信息。
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
}

// String 返回便于命令行和日志输出的单行版本摘要。
func (b BuildInfo) String() string {
	return fmt.Sprintf("salon %s (commit=%s build_time=%s go=%s)", b.Version, b.Commit, b.BuildTime, b.GoVersion)
}

// Info 返回当前进程的构建信息；未通过 ldflags 注入的字段会自动回退读取 runtime/debug.ReadBuildInfo。
func Info() BuildInfo {
	bi, _ := debug.ReadBuildInfo()
	return resolve(Version, Commit, BuildTime, runtime.Version(), bi)
}

func resolve(version, commit, buildTime, goVersion string, bi *debug.BuildInfo) BuildInfo {
	info := BuildInfo{
		Version:   strings.TrimSpace(version),
		Commit:    strings.TrimSpace(commit),
		BuildTime: strings.TrimSpace(buildTime),
		GoVersion: strings.TrimSpace(goVersion),
	}
	if bi != nil {
		if (info.Version == "" || info.Version == "dev") && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			info.Version = bi.Main.Version
		}
		var rev, vcsTime string
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				rev = strings.TrimSpace(s.Value)
			case "vcs.time":
				vcsTime = strings.TrimSpace(s.Value)
			}
		}
		if (info.Commit == "" || info.Commit == "unknown") && rev != "" {
			info.Commit = rev
		}
		if (info.BuildTime == "" || info.BuildTime == "unknown") && vcsTime != "" {
			info.BuildTime = vcsTime
		}
		if info.GoVersion == "" && bi.GoVersion != "" {
			info.GoVersion = bi.GoVersion
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	if info.Commit == "" {
		info.Commit = "unknown"
	}
	if info.BuildTime == "" {
		info.BuildTime = "unknown"
	}
	return info
}
