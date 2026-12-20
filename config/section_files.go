package config

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// filesSection 群文件本地存储与下载参数（config.yaml 的 files 段）。
//
// 群聊里的 file 消息段入站即写 message_files；后台下载 worker 把所有群文件
// 异步拉取到统一的存储根目录（相当于一个小型网盘），按内容寻址：下载后计算
// 字节大小与 sha256，两者都一致即视为同一个文件（跨群、跨机器人很常见），
// 只存一份副本。目录不按项目/群/工作空间划分；项目只是数据库里的逻辑归属：
// 通过 project_groups → message_files.local_path 找到对应文件地址。
// 文件落盘位置：
//
//	<storage_root>/objects/<sha256 前两位>/<sha256>
type filesSection struct {
	// StorageRoot 文件存储根目录（相对路径按工作目录解析）；项目/群不占路径层级。
	StorageRoot string `yaml:"root"`
	// MaxSizeMB 单文件大小上限（MB）；超过上限不下载，标记失败。
	MaxSizeMB *int `yaml:"max_size_mb"`
	// AllowedTypes 允许下载的文件扩展名白名单（不带点，大小写不敏感）；"*" 表示不限类型。
	AllowedTypes []string `yaml:"allowed_types"`
	// DownloadTimeoutSec 单文件下载超时（秒）。
	DownloadTimeoutSec *int `yaml:"download_timeout_sec"`
	// MaxAttempts 下载失败最多重试次数（含首次）。
	MaxAttempts *int `yaml:"max_attempts"`
	// Concurrency 同时下载的文件数。
	Concurrency *int `yaml:"concurrency"`
	// ScanIntervalSec 后台扫描待下载文件的间隔（秒）。
	ScanIntervalSec *int `yaml:"scan_interval_sec"`
}

const (
	defaultStorageRoot     = "data/files"
	defaultFileMaxSizeMB   = 50
	defaultFileTimeoutSec  = 60
	defaultFileMaxAttempts = 3
	defaultFileConcurrency = 2
	defaultFileScanSec     = 5
)

// defaultAllowedFileTypes 默认允许下载的常见文档/图片/压缩包扩展名。
// 只落盘不执行；压缩包不自动解压。
var defaultAllowedFileTypes = []string{
	"md", "txt", "json", "csv", "log", "yaml", "yml", "xml",
	"pdf", "doc", "docx", "xls", "xlsx", "ppt", "pptx",
	"zip", "png", "jpg", "jpeg", "gif", "webp",
}

func (s *filesSection) Name() string { return "files" }

func (s *filesSection) Unmarshal(document *yaml.Node) error {
	return decodeSection(document, s.Name(), s)
}

func (s *filesSection) SetDefaults() {
	s.StorageRoot = strings.TrimSpace(s.StorageRoot)
	if s.StorageRoot == "" {
		s.StorageRoot = defaultStorageRoot
	}
	set := func(target **int, value int) {
		if *target == nil {
			v := value
			*target = &v
		}
	}
	set(&s.MaxSizeMB, defaultFileMaxSizeMB)
	set(&s.DownloadTimeoutSec, defaultFileTimeoutSec)
	set(&s.MaxAttempts, defaultFileMaxAttempts)
	set(&s.Concurrency, defaultFileConcurrency)
	set(&s.ScanIntervalSec, defaultFileScanSec)
	if len(s.AllowedTypes) == 0 {
		s.AllowedTypes = append([]string(nil), defaultAllowedFileTypes...)
		return
	}
	cleaned := make([]string, 0, len(s.AllowedTypes))
	for _, item := range s.AllowedTypes {
		item = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(item, ".")))
		if item != "" {
			cleaned = append(cleaned, item)
		}
	}
	if len(cleaned) == 0 {
		cleaned = append([]string(nil), defaultAllowedFileTypes...)
	}
	s.AllowedTypes = cleaned
}

func (s *filesSection) Validate() error {
	if *s.MaxSizeMB <= 0 {
		return positiveInt("files.max_size_mb", *s.MaxSizeMB, "单文件大小上限")
	}
	if *s.DownloadTimeoutSec <= 0 {
		return positiveInt("files.download_timeout_sec", *s.DownloadTimeoutSec, "单文件下载超时")
	}
	if *s.MaxAttempts <= 0 {
		return positiveInt("files.max_attempts", *s.MaxAttempts, "下载失败重试次数")
	}
	if *s.Concurrency <= 0 {
		return positiveInt("files.concurrency", *s.Concurrency, "同时下载的文件数")
	}
	if *s.ScanIntervalSec <= 0 {
		return positiveInt("files.scan_interval_sec", *s.ScanIntervalSec, "后台扫描间隔")
	}
	return nil
}

func (s *filesSection) convert() FilesConf {
	return FilesConf{
		StorageRoot:        s.StorageRoot,
		MaxSizeBytes:       int64(*s.MaxSizeMB) * 1024 * 1024,
		AllowedTypes:       append([]string(nil), s.AllowedTypes...),
		DownloadTimeoutSec: *s.DownloadTimeoutSec,
		MaxAttempts:        *s.MaxAttempts,
		Concurrency:        *s.Concurrency,
		ScanIntervalSec:    *s.ScanIntervalSec,
	}
}
