package logutil

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"good-review-master/apppath"

	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"gopkg.in/natefinch/lumberjack.v2"
)

var sugar *zap.SugaredLogger
var lumberjackLogger *lumberjack.Logger
var currentLevel = zapcore.DebugLevel

// SetupLogger 初始化 zap 日志：控制台 + 文件（lumberjack 按大小切割，保留 30 天，压缩旧文件）
func SetupLogger() {
	dir := apppath.ExeDir()
	logDir := filepath.Join(dir, "log")
	os.MkdirAll(logDir, 0755)

	// 文件输出：lumberjack 自动切割
	lumberjackLogger = &lumberjack.Logger{
		Filename:   filepath.Join(logDir, "bot.log"),
		MaxSize:    20,   // MB
		MaxBackups: 30,   // 最多保留 30 个旧文件
		MaxAge:     30,   // 最多保留 30 天
		Compress:   true, // 旧文件 gzip 压缩
	}
	fileWriter := zapcore.AddSync(lumberjackLogger)

	// 控制台输出
	consoleWriter := zapcore.AddSync(os.Stdout)

	encoderConfig := zapcore.EncoderConfig{
		TimeKey:       "time",
		LevelKey:      "level",
		NameKey:       "logger",
		CallerKey:     "caller",
		MessageKey:    "msg",
		StacktraceKey: "stacktrace",
		LineEnding:    zapcore.DefaultLineEnding,
		EncodeLevel:   zapcore.CapitalColorLevelEncoder,
		EncodeTime: func(t time.Time, enc zapcore.PrimitiveArrayEncoder) {
			enc.AppendString(t.Format("2006-01-02 15:04:05"))
		},
		EncodeDuration: zapcore.StringDurationEncoder,
		EncodeCaller:   zapcore.ShortCallerEncoder,
	}

	// 双输出：控制台用 console 编码，文件用 console 编码（可读性好）。
	// 级别默认 Debug（MCP 工具调用/选窗决策等 logutil.Debug 明细默认可见）；
	// 设 GOOD_REVIEW_LOG_LEVEL=info|warn|error 可收紧。
	currentLevel = logLevelFromEnv()
	consoleCore := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encoderConfig),
		consoleWriter,
		currentLevel,
	)
	fileCore := zapcore.NewCore(
		zapcore.NewConsoleEncoder(encoderConfig),
		fileWriter,
		currentLevel,
	)

	base := zap.New(zapcore.NewTee(consoleCore, fileCore), zap.AddCaller())
	// AddCallerSkip(1) 跳过 logutil 包装函数帧，让 caller 指向真实调用位置
	sugar = base.WithOptions(zap.AddCallerSkip(1)).Sugar()
	zap.ReplaceGlobals(base)
}

// logLevelFromEnv 从 GOOD_REVIEW_LOG_LEVEL 读日志级别：debug|info|warn|error，未设置或非法值回退 debug
func logLevelFromEnv() zapcore.Level {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GOOD_REVIEW_LOG_LEVEL"))) {
	case "debug", "d":
		return zapcore.DebugLevel
	case "info", "i":
		return zapcore.InfoLevel
	case "warn", "warning", "w":
		return zapcore.WarnLevel
	case "error", "e":
		return zapcore.ErrorLevel
	default:
		return zapcore.DebugLevel
	}
}

// Level 返回当前生效的日志级别，便于启动日志里打印实际级别。
func Level() string {
	return currentLevel.String()
}

// Close 刷新并关闭日志文件（释放句柄）。
//
// 调用点：cmd/good-review 在应用完全停机后、os.Exit 之前调一次；测试用 t.Cleanup 收尾。
// 可重复调用（lumberjack 内部把 file 置空，二次 Close 是空操作）；Sync 的错误特意不返回——
// Windows 控制台句柄 Sync 会报「句柄无效」，那是 stdout 的正常表现，不代表日志没落盘
// （zap 写文件是直接 Write，本来就无缓冲，Sync 只是为了顺手 fsync 一次）。
//
// 注意：Close 之后再打日志不会报错，lumberjack 会重新打开同一个文件——
// 所以只能在「确定不再有人写」的时机调（进程退出前、测试收尾），不要在运行中途调。
func Close() {
	if sugar != nil {
		_ = sugar.Sync()
	}
	if lumberjackLogger != nil {
		_ = lumberjackLogger.Close()
	}
}

// Info 输出 Info 级别日志
func Info(msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Infow(msg, keysAndValues...)
}

// Error 输出 Error 级别日志
func Error(msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Errorw(msg, keysAndValues...)
}

// Warn 输出 Warn 级别日志
func Warn(msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Warnw(msg, keysAndValues...)
}

// Debug 输出 Debug 级别日志
func Debug(msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Debugw(msg, keysAndValues...)
}

// WithTrace 从 ctx 里取出 trace_id，返回可附加到日志字段末尾的 kv 片段。
//
// 没启用追踪、或 ctx 里本来就没有 span 时返回 nil。它是 Ctx 系列函数内部用的，
// 也可以直接用于 sugar 风格的自定义调用；日常埋点请优先用 InfoCtx/ErrorCtx 那四个。
//
// 为什么要有这一族函数：Go 的可变参数不支持"前面几个 kv + 后面展开一个切片"混写，
// 所以 `logutil.Info("...", "k", v, logutil.WithTrace(ctx)...)` 是编译不过的。
func WithTrace(ctx context.Context) []interface{} {
	if ctx == nil {
		return nil
	}
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.HasTraceID() {
		return nil
	}
	return []interface{}{"trace_id", spanContext.TraceID().String()}
}

// withTrace 把 trace_id 追加到字段列表末尾（不变更入参切片的语义，只做一次 append）。
func withTrace(ctx context.Context, keysAndValues []interface{}) []interface{} {
	if extra := WithTrace(ctx); extra != nil {
		return append(keysAndValues, extra...)
	}
	return keysAndValues
}

// InfoCtx 同 Info，但会从 ctx 里带上 trace_id。
// 位置参数是 ctx 而不是可选的 kv：调用点写成 logutil.InfoCtx(ctx, "msg", "k", v)，
// trace_id 一定在最后，日志里不会出现同一字段两处摆放的混乱。
func InfoCtx(ctx context.Context, msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Infow(msg, withTrace(ctx, keysAndValues)...)
}

// ErrorCtx 同 Error，但会从 ctx 里带上 trace_id。
func ErrorCtx(ctx context.Context, msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Errorw(msg, withTrace(ctx, keysAndValues)...)
}

// WarnCtx 同 Warn，但会从 ctx 里带上 trace_id。
func WarnCtx(ctx context.Context, msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Warnw(msg, withTrace(ctx, keysAndValues)...)
}

// DebugCtx 同 Debug，但会从 ctx 里带上 trace_id。
func DebugCtx(ctx context.Context, msg string, keysAndValues ...interface{}) {
	if sugar == nil {
		return
	}
	sugar.Debugw(msg, withTrace(ctx, keysAndValues)...)
}
