package api //nolint:revive

import (
	"encoding/base64"
	"errors"
	"net/http"

	"github.com/bluenviron/mediacommon/v2/pkg/limitedreader"
	"github.com/gin-gonic/gin"

	"github.com/bluenviron/mediamtx/internal/conf/jsonwrapper"
	"github.com/bluenviron/mediamtx/internal/defs"
	"github.com/bluenviron/mediamtx/internal/protocols/jt1078"
)

func (a *API) jtRequest(ctx *gin.Context, dst any) bool {
	err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: 8192}, dst)
	if err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
	}
	return err == nil
}

func (a *API) jtResult(ctx *gin.Context, data any, err error) {
	switch {
	case errors.Is(err, defs.ErrJT1078Conflict):
		a.writeError(ctx, http.StatusConflict, err)
	case err != nil:
		a.writeConfigWriteError(ctx, err)
	case data == nil:
		ctx.JSON(http.StatusOK, gin.H{"code": 0})
	default:
		ctx.JSON(http.StatusOK, gin.H{"code": 0, "data": data})
	}
}

func (a *API) onJT1078Open(ctx *gin.Context) {
	var req defs.APIJT1078Open
	if a.jtRequest(ctx, &req) {
		item, err := a.JT1078.JT1078Open(ctx.Request.Context(), req)
		a.jtResult(ctx, item, err)
	}
}

func (a *API) onJT1078Close(ctx *gin.Context) {
	var req defs.APIJT1078Target
	if a.jtRequest(ctx, &req) {
		a.jtResult(ctx, nil, a.JT1078.JT1078Close(ctx.Request.Context(), req))
	}
}

func (a *API) onJT1078KeepAlive(ctx *gin.Context) {
	var req defs.APIJT1078Target
	if a.jtRequest(ctx, &req) {
		a.jtResult(ctx, nil, a.JT1078.JT1078KeepAlive(ctx.Request.Context(), req))
	}
}

func (a *API) onJT1078Audio(ctx *gin.Context) {
	var req defs.APIJT1078Audio
	if !a.jtRequest(ctx, &req) {
		return
	}
	if (req.PCMA == "") == (req.PCMU == "") {
		a.writeError(ctx, http.StatusBadRequest, errors.New("provide either pcma or pcmu"))
		return
	}
	pt, encoded := byte(jt1078.PCMA), req.PCMA
	if req.PCMU != "" {
		pt, encoded = jt1078.PCMU, req.PCMU
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 || len(data) > 950 {
		a.writeError(ctx, http.StatusBadRequest, errors.New("expected base64 G.711 with 1..950 samples"))
		return
	}
	target := defs.APIJT1078Target{Stream: req.Stream, ID: req.ID}
	a.jtResult(ctx, nil, a.JT1078.JT1078Audio(ctx.Request.Context(), target, pt, data))
}

func (a *API) onJT1078List(ctx *gin.Context) {
	items, err := a.JT1078.JT1078List(ctx.Request.Context(), "")
	a.jtResult(ctx, items, err)
}

func (a *API) onJT1078Get(ctx *gin.Context) {
	name, ok := paramName(ctx)
	if !ok {
		a.writeError(ctx, http.StatusBadRequest, errors.New("invalid stream"))
		return
	}
	items, err := a.JT1078.JT1078List(ctx.Request.Context(), name)
	if err != nil {
		a.jtResult(ctx, nil, err)
		return
	}
	a.jtResult(ctx, items[0], nil)
}
