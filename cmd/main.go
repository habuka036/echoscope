package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

type DumpResponse struct {
	Time           string              `json:"time"`
	RemoteAddr     string              `json:"remote_addr"`
	Method         string              `json:"method"`
	URL            string              `json:"url"`
	Path           string              `json:"path"`
	Query          map[string][]string `json:"query"`
	Headers        map[string][]string `json:"headers"`
	ContentType    string              `json:"content_type"`
	ContentLength  int64               `json:"content_length"`
	BodyText       string              `json:"body_text"`        // 文字列として読める場合
	BodyBase64     string              `json:"body_base64"`      // バイナリでも安全
	JSONParsed     any                 `json:"json_parsed"`      // JSON として解釈できた場合の構造
	FormValues     map[string][]string `json:"form_values"`      // application/x-www-form-urlencoded
	MultipartFiles map[string][]string `json:"multipart_files"`  // フィールド名=>ファイル名
}

func main() {
	e := echo.New()
	e.HideBanner = true

	// CORS: 検証しやすいよう全許可（必要に応じて絞ってください）
	e.Use(middleware.CORS())

	// ログ：NCSA 風に最低限
	e.Use(middleware.LoggerWithConfig(middleware.LoggerConfig{
		Format: `${time_rfc3339} ${remote_ip} ` +
			`"${method} ${uri} ${protocol}" ` +
			`status=${status} len=${bytes_out} time=${latency_human}` + "\n",
	}))

	// どのメソッド/パスでもダンプできるように、代表の /bridge とワイルドカードを用意
	e.Any("/bridge", dumpHandler)
	e.Any("/*", dumpHandler)

	// ヘルスチェック
	e.GET("/healthz", func(c echo.Context) error { return c.String(http.StatusOK, "ok") })

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	log.Printf("dump server listening on :%s", port)
	if err := e.Start(":" + port); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func dumpHandler(c echo.Context) error {
	req := c.Request()

	// リクエストボディ読み取り（大きすぎると危険なので上限を設ける）
	maxBody := int64(1 << 20) // 1 MiB
	if v := os.Getenv("MAX_BODY"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			maxBody = n
		}
	}
	limited := io.LimitReader(req.Body, maxBody)
	body, _ := io.ReadAll(limited)
	// 読み終わったら、後続で参照できるよう差し戻す（このハンドラでは不要だが癖で）
	req.Body = io.NopCloser(bytes.NewBuffer(body))

	// Content-Type / Content-Length
	ct := req.Header.Get(echo.HeaderContentType)
	cl := req.ContentLength

	// 文字列として読める見た目（制御文字は可視化のため置換）
	bodyText := string(body)
	if !utf8Like(body) {
		// バイナリっぽい時は無理に文字列化しない
		bodyText = ""
	}
	// 改行が多すぎるとログが読みにくいので最大長を制限
	const maxText = 8 << 10 // 8KiB
	if len(bodyText) > maxText {
		bodyText = bodyText[:maxText] + "...(truncated)"
	}

	// JSON としてパースを試みる（失敗しても OK）
	var jsonParsed any
	if strings.HasPrefix(strings.ToLower(ct), "application/json") && len(body) > 0 {
		_ = json.Unmarshal(body, &jsonParsed)
	}

	// フォーム（URL Encoded / Multipart）の取り出しも試す
	_ = req.ParseMultipartForm(maxBody)
	formVals := map[string][]string(req.PostForm)
	mpFiles := map[string][]string{}
	if req.MultipartForm != nil && req.MultipartForm.File != nil {
		for field, headers := range req.MultipartForm.File {
			names := make([]string, 0, len(headers))
			for _, fh := range headers {
				names = append(names, fh.Filename)
			}
			mpFiles[field] = names
		}
	}

	resp := DumpResponse{
		Time:           time.Now().Format(time.RFC3339Nano),
		RemoteAddr:     c.RealIP(),
		Method:         req.Method,
		URL:            req.URL.String(),
		Path:           req.URL.Path,
		Query:          map[string][]string(req.URL.Query()),
		Headers:        map[string][]string(req.Header),
		ContentType:    ct,
		ContentLength:  cl,
		BodyText:       bodyText,
		BodyBase64:     base64.StdEncoding.EncodeToString(body),
		JSONParsed:     jsonParsed,
		FormValues:     formVals,
		MultipartFiles: mpFiles,
	}

	// サーバ側ログにも綺麗に出す
	logJSON, _ := json.MarshalIndent(resp, "", "  ")
	log.Printf("[dump]\n%s\n", string(logJSON))

	return c.JSONPretty(http.StatusOK, resp, "  ")
}

// ざっくり「UTF-8っぽい？」を判定（厳密ではない）
func utf8Like(b []byte) bool {
	// 単純に 0 バイトが無い & 可視化不能な制御文字が多くない
	if bytes.Contains(b, []byte{0x00}) {
		return false
	}
	// 0x07以下/0x7F は多すぎると怪しい
	ctl := 0
	for _, x := range b {
		if x < 0x09 || x == 0x7f {
			ctl++
		}
	}
	return ctl < len(b)/16+4
}

