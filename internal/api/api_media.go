package api

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/bluenviron/mediamtx/internal/auth"
	"github.com/bluenviron/mediamtx/internal/conf"
	"github.com/bluenviron/mediamtx/internal/defs"
)

func (a *API) onSnapshot(ctx *gin.Context) {
	name, ok := paramName(ctx)
	if !ok || conf.IsValidPathName(name) != nil {
		ctx.Status(400)
		return
	}
	creds := &auth.Credentials{}
	creds.FromHTTP(ctx.Request)
	data, err := a.SnapshotJPEG(ctx.Request.Context(), defs.PathAccessRequest{
		Name:        name,
		Credentials: creds,
		IP:          net.ParseIP(ctx.ClientIP()),
		Query:       ctx.Request.URL.RawQuery,
		UserAgent:   ctx.Request.UserAgent(),
	})
	if err != nil {
		if _, isAuthErr := errors.AsType[*auth.Error](err); isAuthErr {
			ctx.Status(http.StatusForbidden)
			return
		}
		a.writeError(ctx, http.StatusServiceUnavailable, err)
		return
	}
	ctx.Header("Cache-Control", "no-store")
	ctx.Data(200, "image/jpeg", data)
}

func (a *API) onURLs(ctx *gin.Context) {
	name, ok := paramName(ctx)
	if !ok || conf.IsValidPathName(name) != nil {
		ctx.Status(400)
		return
	}
	host := ctx.Request.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil && ip.To4() == nil {
		host = "[" + ip.String() + "]"
	}
	path := (&url.URL{Path: "/" + name}).EscapedPath()
	links := map[string]string{}
	for key, base := range a.Endpoints(a.Parent.APIConfigUnredactedSnapshot()) {
		base = strings.ReplaceAll(base, "{host}", host)
		switch key {
		case "SRT":
			links[key] = base + "?streamid=read:" + name
		case "HTTP-FLV":
			links[key] = base + path + ".flv"
		case "HTTP-fMP4":
			links[key] = base + path + ".mp4"
		case "WebRTC":
			links[key] = base + path + "/"
			links["WHEP"] = base + path + "/whep"
		case "HLS":
			links[key] = base + path + "/index.m3u8"
		default:
			links[key] = base + path
		}
	}
	ctx.JSON(http.StatusOK, links)
}
