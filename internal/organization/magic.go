package organization

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	videoMagicReadBytes    = 564
	asfVideoMagicReadBytes = 4096
)

var (
	asfMagicHeader = []byte{
		0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11,
		0xA6, 0xD9, 0x00, 0xAA, 0x00, 0x62, 0xCE, 0x6C,
	}
	// ASF_Video_Media GUID: BC19EFC0-5B4D-11CF-A8FD-00805F5C442B (little-endian).
	// 用于区分 WMV（含视频流）与 WMA（纯音频 ASF）。
	asfVideoMediaGUID = []byte{
		0xC0, 0xEF, 0x19, 0xBC, 0x4D, 0x5B, 0xCF, 0x11,
		0xA8, 0xFD, 0x00, 0x80, 0x5F, 0x5C, 0x44, 0x2B,
	}
)

// knownNonVideoExtensions 列出明确属于非视频的常见扩展名，避免对伴生字幕、图片、NFO、纯音频容器与临时文件触发磁盘探测。
// 注意：刻意不把 `.aac`/`.dts`/`.ac3`/`.eac3`/`.flac` 放进排除表，因为无扩展名发布名常以音频编码词结尾（如 Movie.2024.1080p.AAC），
// 而真实纯音频文件不会携带视频容器魔数，不会误判。
var knownNonVideoExtensions = map[string]struct{}{
	".srt": {}, ".ass": {}, ".ssa": {}, ".sub": {}, ".sup": {}, ".vtt": {}, ".idx": {}, ".lrc": {},
	".mka": {}, ".m4a": {}, ".m4b": {}, ".m4p": {}, ".wma": {}, ".mp3": {}, ".wav": {}, ".ogg": {}, ".opus": {},
	".nfo": {}, ".xml": {}, ".json": {}, ".txt": {}, ".md": {}, ".log": {}, ".ini": {}, ".cfg": {}, ".conf": {}, ".yaml": {}, ".yml": {},
	".jpg": {}, ".jpeg": {}, ".png": {}, ".webp": {}, ".gif": {}, ".bmp": {}, ".svg": {}, ".ico": {}, ".tiff": {},
	".heic": {}, ".heif": {}, ".avif": {},
	".torrent": {}, ".magnet": {}, ".part": {}, ".!qb": {}, ".tmp": {}, ".temp": {}, ".bak": {}, ".download": {}, ".crdownload": {},
	".zip": {}, ".rar": {}, ".7z": {}, ".tar": {}, ".gz": {}, ".bz2": {}, ".xz": {}, ".sfv": {}, ".md5": {}, ".sha256": {},
	".pdf": {}, ".html": {}, ".htm": {}, ".css": {}, ".js": {}, ".py": {}, ".go": {}, ".sh": {}, ".bat": {}, ".ps1": {},
	".exe": {}, ".dll": {}, ".so": {}, ".dylib": {}, ".db": {}, ".sqlite": {}, ".sqlite3": {},
}

// isoBMFFVideoBrands 白名单列出明确代表视频容器的 ISO BMFF ftyp 主品牌，
// 避免把 M4A/M4B 音频（"M4A "/"M4B "）或 HEIC/AVIF 图片（"heic"/"avif"/"mif1"）误判为 .mp4。
var isoBMFFVideoBrands = map[string]string{
	"qt  ": ".mov",
	"isom": ".mp4",
	"iso2": ".mp4",
	"iso3": ".mp4",
	"iso4": ".mp4",
	"iso5": ".mp4",
	"iso6": ".mp4",
	"mp41": ".mp4",
	"mp42": ".mp4",
	"avc1": ".mp4",
	"M4V ": ".mp4",
	"mp71": ".mp4",
	"3gp4": ".mp4",
	"3gp5": ".mp4",
	"3gp6": ".mp4",
	"3g2a": ".mp4",
	"f4v ": ".mp4",
	"dash": ".mp4",
	"MSNV": ".mp4",
}

// IsVideoFile 判断路径是否为受支持的视频文件：
// 先按扩展名快速判定；若缺失或未识别为视频扩展名（且非已知非视频后缀），回退读取文件头魔数识别容器格式。
func IsVideoFile(filePath string) bool {
	if IsVideoFilename(filePath) {
		return true
	}
	ext := DetectVideoExtension(filePath)
	if ext == "" {
		return false
	}
	return IsMediaExt(ext) || ext == ".webm"
}

// DetectVideoExtension 在路径不具备受支持视频扩展名时，通过文件头魔数推断容器扩展名（含前导点，如 ".mkv"）。
// 对于已有受支持视频扩展名、已知非视频扩展名、目录或不可读文件，直接返回空串。
func DetectVideoExtension(filePath string) string {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" || IsVideoFilename(trimmed) {
		return ""
	}
	ext := strings.ToLower(filepath.Ext(trimmed))
	if ext != "" {
		if _, skip := knownNonVideoExtensions[ext]; skip {
			return ""
		}
	}

	info, err := os.Stat(trimmed)
	if err != nil || info.IsDir() || info.Size() < 4 {
		return ""
	}
	file, err := os.Open(trimmed)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()

	var buf [videoMagicReadBytes]byte
	n, err := io.ReadFull(file, buf[:])
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return ""
	}
	header := buf[:n]
	if n >= len(asfMagicHeader) && bytes.Equal(header[:len(asfMagicHeader)], asfMagicHeader) {
		// ASF 容器可能是 WMV 视频或 WMA 纯音频，继续多读头部确认是否包含 ASF_Video_Media GUID。
		var extra [asfVideoMagicReadBytes - videoMagicReadBytes]byte
		en, rErr := io.ReadFull(file, extra[:])
		if rErr == nil || rErr == io.EOF || rErr == io.ErrUnexpectedEOF {
			full := make([]byte, n+en)
			copy(full, header)
			copy(full[n:], extra[:en])
			return detectVideoExtensionFromMagic(full)
		}
	}
	return detectVideoExtensionFromMagic(header)
}

func detectVideoExtensionFromMagic(header []byte) string {
	n := len(header)
	if n < 4 {
		return ""
	}

	// Matroska / WebM (EBML header: 0x1A 0x45 0xDF 0xA3)
	if header[0] == 0x1A && header[1] == 0x45 && header[2] == 0xDF && header[3] == 0xA3 {
		scanLen := min(n, 64)
		if bytes.Contains(bytes.ToLower(header[:scanLen]), []byte("webm")) {
			return ".webm"
		}
		return ".mkv"
	}

	// ISO Base Media File Format: 仅放行明确的视频主品牌，拒绝 M4A/M4B/HEIC/AVIF 等。
	if n >= 12 && string(header[4:8]) == "ftyp" {
		if ext, ok := isoBMFFVideoBrands[string(header[8:12])]; ok {
			return ext
		}
		return ""
	}

	// AVI (RIFF....AVI )
	if n >= 12 && string(header[0:4]) == "RIFF" && string(header[8:12]) == "AVI " {
		return ".avi"
	}

	// FLV ("FLV\x01")
	if header[0] == 'F' && header[1] == 'L' && header[2] == 'V' && header[3] == 0x01 {
		return ".flv"
	}

	// RealMedia / RMVB (".RMF")
	if string(header[0:4]) == ".RMF" {
		return ".rmvb"
	}

	// ASF / WMV: 必须包含 ASF_Video_Media GUID，避免把 WMA 纯音频误判为 WMV。
	if n >= len(asfMagicHeader) && bytes.Equal(header[:len(asfMagicHeader)], asfMagicHeader) {
		if bytes.Contains(header, asfVideoMediaGUID) {
			return ".wmv"
		}
		return ""
	}

	// MPEG Program Stream (Pack Start Code: 0x00 0x00 0x01 0xBA)
	if header[0] == 0x00 && header[1] == 0x00 && header[2] == 0x01 && header[3] == 0xBA {
		return ".mpg"
	}

	// MPEG Transport Stream: 3 consecutive 188-byte packets starting with sync byte 0x47
	if n >= 377 && header[0] == 0x47 && header[188] == 0x47 && header[376] == 0x47 {
		return ".ts"
	}

	// BDAV MPEG-2 Transport Stream (M2TS): 4-byte timecode + 188-byte packet (stride 192)
	if n >= 389 && header[4] == 0x47 && header[196] == 0x47 && header[388] == 0x47 {
		return ".m2ts"
	}

	return ""
}
