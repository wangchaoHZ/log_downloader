package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	listenHost = "0.0.0.0"
	listenPort = 8004

	logDir = "/home/work/runloger/logs"

	snapshotDir = "/tmp/runlog_downloader_snapshots"

	snapshotExpireHours = 6

	copyBufferSize = 256 * 1024
)

type LogFileItem struct {
	Name        string
	SizeText    string
	ModTimeText string
	DownloadURL string
	Size        int64
	ModTime     time.Time
}

var pageTpl = template.Must(template.New("index").Parse(`
<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<title>运行日志下载</title>
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<style>
body {
    margin: 0;
    background: #f4f6f8;
    font-family: Arial, "Microsoft YaHei", sans-serif;
    color: #1f2937;
}
.header {
    background: #111827;
    color: white;
    padding: 18px 30px;
    font-size: 22px;
    font-weight: bold;
}
.container {
    max-width: 1100px;
    margin: 28px auto;
    background: white;
    border-radius: 12px;
    padding: 24px;
    box-shadow: 0 6px 24px rgba(0,0,0,0.08);
}
.path {
    background: #f9fafb;
    border: 1px solid #e5e7eb;
    padding: 12px;
    border-radius: 8px;
    font-family: Consolas, monospace;
    margin-bottom: 18px;
}
.toolbar {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: 18px;
}
.btn {
    display: inline-block;
    padding: 8px 14px;
    background: #2563eb;
    color: white;
    text-decoration: none;
    border-radius: 7px;
    font-size: 14px;
}
.btn:hover {
    background: #1d4ed8;
}
.btn-gray {
    background: #4b5563;
}
.btn-gray:hover {
    background: #374151;
}
.btn-red {
    background: #dc2626;
}
.btn-red:hover {
    background: #b91c1c;
}
table {
    width: 100%;
    border-collapse: collapse;
    font-size: 14px;
}
th {
    background: #f9fafb;
    padding: 12px;
    border-bottom: 1px solid #e5e7eb;
    text-align: left;
}
td {
    padding: 12px;
    border-bottom: 1px solid #f0f0f0;
}
tr:hover {
    background: #f8fbff;
}
.file {
    font-family: Consolas, monospace;
}
.empty {
    text-align: center;
    padding: 40px;
    color: #777;
}
.footer {
    margin-top: 20px;
    font-size: 13px;
    color: #777;
}
</style>
</head>
<body>
<div class="header">运行日志下载</div>

<div class="container">
    <div class="path">日志目录：{{.LogDir}}</div>

    <div class="toolbar">
        <div>共 {{len .Files}} 个日志文件，总大小 {{.TotalSizeText}}</div>
        <div>
            <a class="btn btn-gray" href="/">刷新</a>
            <a class="btn btn-red" href="/download_all">打包下载全部日志</a>
        </div>
    </div>

    {{if .Files}}
    <table>
        <thead>
        <tr>
            <th>文件名</th>
            <th>大小</th>
            <th>修改时间</th>
            <th>操作</th>
        </tr>
        </thead>
        <tbody>
        {{range .Files}}
        <tr>
            <td class="file">{{.Name}}</td>
            <td>{{.SizeText}}</td>
            <td>{{.ModTimeText}}</td>
            <td><a class="btn" href="{{.DownloadURL}}">稳定下载</a></td>
        </tr>
        {{end}}
        </tbody>
    </table>
    {{else}}
    <div class="empty">当前没有日志文件</div>
    {{end}}

    <div class="footer">
        下载逻辑：点击下载时，程序会先生成日志快照，再从快照文件下载，避免原日志正在写入导致下载不稳定。
    </div>
</div>
</body>
</html>
`))

func main() {
	if err := os.MkdirAll(logDir, 0755); err != nil {
		log.Fatalf("创建日志目录失败: %v", err)
	}

	if err := os.MkdirAll(snapshotDir, 0755); err != nil {
		log.Fatalf("创建快照目录失败: %v", err)
	}

	cleanExpiredSnapshots()
	go snapshotCleanerLoop()

	mux := http.NewServeMux()
	mux.HandleFunc("/", indexHandler)
	mux.HandleFunc("/download", downloadHandler)
	mux.HandleFunc("/snapshot", snapshotFileHandler)
	mux.HandleFunc("/download_all", downloadAllHandler)
	mux.HandleFunc("/healthz", healthHandler)

	handler := recoverMiddleware(accessLogMiddleware(mux))

	addr := net.JoinHostPort(listenHost, fmt.Sprintf("%d", listenPort))

	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,

		// 关键点：
		// 不设置 WriteTimeout，避免大文件或慢网速下载时被服务端强制切断。
		WriteTimeout: 0,
	}

	log.Printf("日志下载服务启动: http://%s", addr)
	log.Printf("日志目录: %s", logDir)
	log.Printf("快照目录: %s", snapshotDir)

	errCh := make(chan error, 1)

	go func() {
		errCh <- server.ListenAndServe()
	}()

	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-stopCh:
		log.Printf("收到退出信号: %s", sig.String())
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP服务异常退出: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Printf("优雅退出失败: %v", err)
		_ = server.Close()
	}

	log.Printf("日志下载服务已停止")
}

func indexHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	files, total, err := listLogFiles()
	if err != nil {
		http.Error(w, "读取日志目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	data := struct {
		LogDir        string
		Files         []LogFileItem
		TotalSizeText string
	}{
		LogDir:        logDir,
		Files:         files,
		TotalSizeText: formatSize(total),
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if err := pageTpl.Execute(w, data); err != nil {
		http.Error(w, "页面渲染失败", http.StatusInternalServerError)
		return
	}
}

func downloadHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只允许GET请求", http.StatusMethodNotAllowed)
		return
	}

	fileName := r.URL.Query().Get("file")
	srcPath, info, err := safeLogFilePath(fileName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	id, snapName, err := createSingleFileSnapshot(r.Context(), srcPath, info.Name(), info.Size())
	if err != nil {
		http.Error(w, "创建下载快照失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	target := "/snapshot?id=" + url.QueryEscape(id) + "&file=" + url.QueryEscape(snapName)

	http.Redirect(w, r, target, http.StatusFound)
}

func snapshotFileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只允许GET请求", http.StatusMethodNotAllowed)
		return
	}

	id := r.URL.Query().Get("id")
	fileName := r.URL.Query().Get("file")

	snapPath, info, err := safeSnapshotFilePath(id, fileName)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	f, err := os.Open(snapPath)
	if err != nil {
		http.Error(w, "打开快照文件失败", http.StatusNotFound)
		return
	}
	defer f.Close()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", contentDisposition(info.Name()))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")

	// 关键点：
	// ServeContent 支持 Range 请求，浏览器/下载器可断点续传。
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func downloadAllHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "只允许GET请求", http.StatusMethodNotAllowed)
		return
	}

	files, _, err := listLogFiles()
	if err != nil {
		http.Error(w, "读取日志目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if len(files) == 0 {
		http.Error(w, "当前没有日志文件", http.StatusNotFound)
		return
	}

	id, zipName, err := createZipSnapshot(r.Context(), files)
	if err != nil {
		http.Error(w, "创建压缩快照失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	target := "/snapshot?id=" + url.QueryEscape(id) + "&file=" + url.QueryEscape(zipName)

	http.Redirect(w, r, target, http.StatusFound)
}

func listLogFiles() ([]LogFileItem, int64, error) {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil, 0, err
	}

	var files []LogFileItem
	var total int64

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		fullPath := filepath.Join(logDir, entry.Name())

		lstat, err := os.Lstat(fullPath)
		if err != nil {
			continue
		}

		if lstat.Mode()&os.ModeSymlink != 0 {
			continue
		}

		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}

		if !info.Mode().IsRegular() {
			continue
		}

		name := info.Name()
		size := info.Size()
		total += size

		files = append(files, LogFileItem{
			Name:        name,
			Size:        size,
			SizeText:    formatSize(size),
			ModTime:     info.ModTime(),
			ModTimeText: info.ModTime().Format("2006-01-02 15:04:05"),
			DownloadURL: "/download?file=" + url.QueryEscape(name),
		})
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].ModTime.After(files[j].ModTime)
	})

	return files, total, nil
}

func safeLogFilePath(fileName string) (string, os.FileInfo, error) {
	if fileName == "" {
		return "", nil, fmt.Errorf("文件名为空")
	}

	if strings.Contains(fileName, "/") || strings.Contains(fileName, "\\") {
		return "", nil, fmt.Errorf("非法文件名")
	}

	base := filepath.Base(fileName)
	if base != fileName {
		return "", nil, fmt.Errorf("非法文件名")
	}

	fullPath := filepath.Join(logDir, base)

	absLogDir, err := filepath.Abs(logDir)
	if err != nil {
		return "", nil, fmt.Errorf("日志目录异常")
	}

	absPath, err := filepath.Abs(fullPath)
	if err != nil {
		return "", nil, fmt.Errorf("文件路径异常")
	}

	rel, err := filepath.Rel(absLogDir, absPath)
	if err != nil {
		return "", nil, fmt.Errorf("路径校验失败")
	}

	if rel == "." || strings.HasPrefix(rel, "..") {
		return "", nil, fmt.Errorf("文件不在日志目录内")
	}

	lstat, err := os.Lstat(absPath)
	if err != nil {
		return "", nil, fmt.Errorf("文件不存在")
	}

	if lstat.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("不允许下载软链接文件")
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return "", nil, fmt.Errorf("读取文件信息失败")
	}

	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("只允许下载普通文件")
	}

	return absPath, info, nil
}

func safeSnapshotFilePath(id string, fileName string) (string, os.FileInfo, error) {
	if !isSafeID(id) {
		return "", nil, fmt.Errorf("非法快照ID")
	}

	if fileName == "" {
		return "", nil, fmt.Errorf("文件名为空")
	}

	if strings.Contains(fileName, "/") || strings.Contains(fileName, "\\") {
		return "", nil, fmt.Errorf("非法文件名")
	}

	base := filepath.Base(fileName)
	if base != fileName {
		return "", nil, fmt.Errorf("非法文件名")
	}

	dir := filepath.Join(snapshotDir, id)
	fullPath := filepath.Join(dir, base)

	absRoot, err := filepath.Abs(snapshotDir)
	if err != nil {
		return "", nil, fmt.Errorf("快照目录异常")
	}

	absPath, err := filepath.Abs(fullPath)
	if err != nil {
		return "", nil, fmt.Errorf("快照路径异常")
	}

	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return "", nil, fmt.Errorf("快照路径校验失败")
	}

	if rel == "." || strings.HasPrefix(rel, "..") {
		return "", nil, fmt.Errorf("快照文件不在允许目录内")
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return "", nil, fmt.Errorf("快照文件不存在")
	}

	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("快照不是普通文件")
	}

	return absPath, info, nil
}

func createSingleFileSnapshot(ctx context.Context, srcPath string, originalName string, initialSize int64) (string, string, error) {
	id, err := newSnapshotID()
	if err != nil {
		return "", "", err
	}

	safeName := sanitizeFileName(originalName)

	snapSubDir := filepath.Join(snapshotDir, id)
	if err := os.MkdirAll(snapSubDir, 0755); err != nil {
		return "", "", err
	}

	dstPath := filepath.Join(snapSubDir, safeName)
	tmpPath := dstPath + ".part"

	if err := copyFileSnapshot(ctx, srcPath, tmpPath, initialSize); err != nil {
		_ = os.RemoveAll(snapSubDir)
		return "", "", err
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.RemoveAll(snapSubDir)
		return "", "", err
	}

	return id, safeName, nil
}

func createZipSnapshot(ctx context.Context, files []LogFileItem) (string, string, error) {
	id, err := newSnapshotID()
	if err != nil {
		return "", "", err
	}

	snapSubDir := filepath.Join(snapshotDir, id)
	if err := os.MkdirAll(snapSubDir, 0755); err != nil {
		return "", "", err
	}

	zipName := fmt.Sprintf("runlogs_%s.zip", time.Now().Format("20060102_150405"))

	dstPath := filepath.Join(snapSubDir, zipName)
	tmpPath := dstPath + ".part"

	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		_ = os.RemoveAll(snapSubDir)
		return "", "", err
	}

	zw := zip.NewWriter(out)

	ok := false
	defer func() {
		if !ok {
			_ = zw.Close()
			_ = out.Close()
			_ = os.RemoveAll(snapSubDir)
		}
	}()

	buf := make([]byte, copyBufferSize)

	for _, item := range files {
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		default:
		}

		srcPath, info, err := safeLogFilePath(item.Name)
		if err != nil {
			continue
		}

		src, err := os.Open(srcPath)
		if err != nil {
			continue
		}

		header, err := zip.FileInfoHeader(info)
		if err != nil {
			_ = src.Close()
			continue
		}

		header.Name = sanitizeFileName(info.Name())
		header.Method = zip.Deflate

		writer, err := zw.CreateHeader(header)
		if err != nil {
			_ = src.Close()
			continue
		}

		_, copyErr := copyNWithContext(ctx, writer, src, info.Size(), buf)
		_ = src.Close()

		if copyErr != nil && copyErr != io.EOF && copyErr != io.ErrUnexpectedEOF {
			return "", "", copyErr
		}
	}

	if err := zw.Close(); err != nil {
		return "", "", err
	}

	if err := out.Sync(); err != nil {
		return "", "", err
	}

	if err := out.Close(); err != nil {
		return "", "", err
	}

	if err := os.Rename(tmpPath, dstPath); err != nil {
		return "", "", err
	}

	ok = true

	return id, zipName, nil
}

func copyFileSnapshot(ctx context.Context, srcPath string, tmpPath string, size int64) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}

	ok := false
	defer func() {
		if !ok {
			_ = dst.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	buf := make([]byte, copyBufferSize)

	_, err = copyNWithContext(ctx, dst, src, size, buf)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return err
	}

	if err := dst.Sync(); err != nil {
		return err
	}

	if err := dst.Close(); err != nil {
		return err
	}

	ok = true
	return nil
}

func copyNWithContext(ctx context.Context, dst io.Writer, src io.Reader, n int64, buf []byte) (int64, error) {
	var written int64

	for written < n {
		select {
		case <-ctx.Done():
			return written, ctx.Err()
		default:
		}

		remain := n - written
		readSize := int64(len(buf))
		if remain < readSize {
			readSize = remain
		}

		nr, er := src.Read(buf[:readSize])
		if nr > 0 {
			nw, ew := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if ew != nil {
				return written, ew
			}
			if nw != nr {
				return written, io.ErrShortWrite
			}
		}

		if er != nil {
			return written, er
		}
	}

	return written, nil
}

func newSnapshotID() (string, error) {
	var b [16]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	return hex.EncodeToString(b[:]), nil
}

func isSafeID(id string) bool {
	if len(id) != 32 {
		return false
	}

	for _, c := range id {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}

	return true
}

func sanitizeFileName(name string) string {
	name = filepath.Base(name)
	name = strings.ReplaceAll(name, `"`, "")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", "")
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")

	if name == "" || name == "." || name == ".." {
		name = "download.log"
	}

	return name
}

func contentDisposition(name string) string {
	name = sanitizeFileName(name)

	escaped := url.PathEscape(name)

	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, name, escaped)
}

func healthHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok\n"))
}

func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				log.Printf("HTTP panic recovered: %v", v)
				http.Error(w, "internal server error", http.StatusInternalServerError)
			}
		}()

		next.ServeHTTP(w, r)
	})
}

func accessLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		begin := time.Now()

		rr := &responseRecorder{
			ResponseWriter: w,
			statusCode:     http.StatusOK,
		}

		next.ServeHTTP(rr, r)

		log.Printf(
			"%s %s %s status=%d bytes=%d cost=%s remote=%s",
			r.Method,
			r.URL.Path,
			r.URL.RawQuery,
			rr.statusCode,
			rr.bytes,
			time.Since(begin),
			r.RemoteAddr,
		)
	})
}

type responseRecorder struct {
	http.ResponseWriter
	statusCode int
	bytes      int64
}

func (r *responseRecorder) WriteHeader(code int) {
	r.statusCode = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func cleanExpiredSnapshots() {
	entries, err := os.ReadDir(snapshotDir)
	if err != nil {
		return
	}

	expireBefore := time.Now().Add(-time.Duration(snapshotExpireHours) * time.Hour)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		fullPath := filepath.Join(snapshotDir, entry.Name())

		info, err := entry.Info()
		if err != nil {
			continue
		}

		if info.ModTime().Before(expireBefore) {
			_ = os.RemoveAll(fullPath)
		}
	}
}

func snapshotCleanerLoop() {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		cleanExpiredSnapshots()
	}
}

func formatSize(size int64) string {
	const (
		KB = 1024
		MB = 1024 * KB
		GB = 1024 * MB
	)

	switch {
	case size >= GB:
		return fmt.Sprintf("%.2f GB", float64(size)/float64(GB))
	case size >= MB:
		return fmt.Sprintf("%.2f MB", float64(size)/float64(MB))
	case size >= KB:
		return fmt.Sprintf("%.2f KB", float64(size)/float64(KB))
	default:
		return fmt.Sprintf("%d B", size)
	}
}
