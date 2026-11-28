// Package check is sonare-piped-backend/scripts/checkPiped.sh in Go (the phone has no bash, curl
// or jq): search, album contents, stream extraction with PoTokens, and reading audio past the
// first megabyte. The things YouTube changes break.
package check

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Step struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Millis int64  `json:"ms"`
}

type Result struct {
	At    time.Time `json:"at"`
	OK    bool      `json:"ok"`
	Steps []Step    `json:"steps"`
}

// Checker runs the checks against Piped at Base. Media URLs Piped hands out point at the public
// proxy; ProxyBase (the local proxy) replaces their origin so the check doesn't leave the phone.
type Checker struct {
	Base      string // http://127.0.0.1:18090
	ProxyBase string // http://127.0.0.1:18091
	Client    *http.Client
}

func (c *Checker) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (c *Checker) getJSON(ctx context.Context, path string, v any) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", c.Base+path, nil)
	resp, err := c.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != 200 {
		var e struct {
			Message string `json:"message"`
			Error   string `json:"error"`
		}
		json.Unmarshal(body, &e)
		msg := e.Message
		if msg == "" {
			msg = e.Error
		}
		if len(msg) > 160 {
			msg = msg[:160]
		}
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, msg)
	}
	return json.Unmarshal(body, v)
}

func (c *Checker) Run(ctx context.Context) Result {
	res := Result{At: time.Now(), OK: true}
	add := func(name string, start time.Time, err error, detail string) bool {
		s := Step{Name: name, OK: err == nil, Detail: detail, Millis: time.Since(start).Milliseconds()}
		if err != nil {
			s.Detail = err.Error()
			res.OK = false
		}
		res.Steps = append(res.Steps, s)
		return err == nil
	}

	t := time.Now()
	var search struct {
		Items []struct {
			URL string `json:"url"`
		} `json:"items"`
	}
	err := c.getJSON(ctx, "/search?q="+url.QueryEscape("Coldplay Yellow")+"&filter=music_songs", &search)
	videoID := ""
	for _, it := range search.Items {
		if strings.HasPrefix(it.URL, "/watch?v=") {
			videoID = strings.TrimPrefix(it.URL, "/watch?v=")
			break
		}
	}
	if err == nil && videoID == "" {
		err = fmt.Errorf("no songs in the results")
	}
	if !add("search", t, err, "first song "+videoID) {
		return res
	}

	t = time.Now()
	var albums struct {
		Items []struct {
			URL string `json:"url"`
		} `json:"items"`
	}
	err = c.getJSON(ctx, "/search?q="+url.QueryEscape("Coldplay Parachutes")+"&filter=music_albums", &albums)
	listID := ""
	for _, it := range albums.Items {
		if strings.HasPrefix(it.URL, "/playlist?list=") {
			listID = strings.TrimPrefix(it.URL, "/playlist?list=")
			break
		}
	}
	if err == nil && listID == "" {
		err = fmt.Errorf("no albums in the results")
	}
	if err == nil {
		var pl struct {
			RelatedStreams []json.RawMessage `json:"relatedStreams"`
		}
		err = c.getJSON(ctx, "/playlists/"+listID, &pl)
		if err == nil && len(pl.RelatedStreams) == 0 {
			err = fmt.Errorf("album %s has no tracks", listID)
		}
		if err == nil {
			add("album", t, nil, fmt.Sprintf("%d tracks", len(pl.RelatedStreams)))
		}
	}
	if err != nil {
		add("album", t, err, "")
	}

	t = time.Now()
	var streams struct {
		AudioStreams []struct {
			URL      string `json:"url"`
			MimeType string `json:"mimeType"`
			Bitrate  int    `json:"bitrate"`
		} `json:"audioStreams"`
	}
	err = c.getJSON(ctx, "/streams/"+videoID, &streams)
	audio := streams.AudioStreams[:0]
	for _, a := range streams.AudioStreams {
		if strings.HasPrefix(a.MimeType, "audio/") {
			audio = append(audio, a)
		}
	}
	if err == nil && len(audio) == 0 {
		err = fmt.Errorf("no audio-only formats (PoTokens from bg-helper?)")
	}
	if !add("streams", t, err, fmt.Sprintf("%d audio formats", len(audio))) {
		return res
	}

	t = time.Now()
	sort.Slice(audio, func(i, j int) bool { return audio[i].Bitrate > audio[j].Bitrate })
	code, err := c.rangeGet(ctx, audio[0].URL, "bytes=1048576-1049599")
	if err == nil && code != 206 && code != 200 {
		err = fmt.Errorf("audio past 1 MB answered HTTP %d", code)
	}
	add("audio", t, err, fmt.Sprintf("HTTP %d past 1 MB", code))
	return res
}

func (c *Checker) rangeGet(ctx context.Context, raw, rng string) (int, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return 0, err
	}
	if c.ProxyBase != "" && u.Query().Get("host") != "" {
		pb, _ := url.Parse(c.ProxyBase)
		u.Scheme, u.Host = pb.Scheme, pb.Host
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("Range", rng)
	resp, err := c.client().Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	return resp.StatusCode, nil
}
