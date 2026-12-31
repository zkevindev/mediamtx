package api //nolint:revive

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/bluenviron/mediacommon/v2/pkg/limitedreader"
	"github.com/gin-gonic/gin"

	"github.com/bluenviron/mediamtx/internal/conf/jsonwrapper"
	"github.com/bluenviron/mediamtx/internal/defs"
)

func (a *API) writeGBError(ctx *gin.Context, err error) {
	if errors.Is(err, defs.ErrGB28181Conflict) {
		a.writeError(ctx, http.StatusConflict, err)
		return
	}
	if errors.Is(err, defs.ErrGB28181SessionNotFound) {
		a.writeError(ctx, http.StatusNotFound, err)
		return
	}
	a.writeConfigWriteError(ctx, err)
}

func (a *API) onGB28181Open(ctx *gin.Context) {
	var req defs.APIGB28181Open
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	item, err := a.GB28181.GB28181Open(ctx.Request.Context(), req)
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0, "data": item})
}

func (a *API) onGB28181KeepAlive(ctx *gin.Context) {
	var req defs.APIGB28181KeepAlive
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	if err := a.GB28181.GB28181KeepAlive(ctx.Request.Context(), req); err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0})
}

func (a *API) onGB28181Close(ctx *gin.Context) {
	var req defs.APIGB28181Close
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	if err := a.GB28181.GB28181Close(ctx.Request.Context(), req); err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0})
}

func (a *API) onGB28181Get(ctx *gin.Context) {
	name, ok := paramName(ctx)
	if !ok {
		a.writeError(ctx, http.StatusBadRequest, fmt.Errorf("invalid stream"))
		return
	}
	items, err := a.GB28181.GB28181List(ctx.Request.Context(), name)
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0, "data": items[0]})
}

func (a *API) onGB28181List(ctx *gin.Context) {
	items, err := a.GB28181.GB28181List(ctx.Request.Context(), "")
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0, "data": items})
}

func (a *API) onGB28181SendOpen(ctx *gin.Context) {
	var req defs.APIGB28181SendOpen
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	item, err := a.GB28181.GB28181SendOpen(ctx.Request.Context(), req)
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, item)
}

func (a *API) onGB28181SendClose(ctx *gin.Context) {
	var req defs.APIGB28181SendClose
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	if err := a.GB28181.GB28181SendClose(ctx.Request.Context(), req); err != nil {
		a.writeGBError(ctx, err)
		return
	}
	a.writeOK(ctx)
}

func (a *API) onGB28181SendList(ctx *gin.Context) {
	items, err := a.GB28181.GB28181SendList(ctx.Request.Context(), ctx.Query("stream"))
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}

	items = search(items, ctx.Query("search"), func(s defs.APIGB28181SendSession) string {
		return s.Stream
	})

	data := &defs.APIGB28181SendSessionList{
		ItemCount: len(items),
		Items:     items,
	}
	pageCount, err := paginate(&data.Items, ctx.Query("itemsPerPage"), ctx.Query("page"))
	if err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	data.PageCount = pageCount

	ctx.JSON(http.StatusOK, data)
}

func (a *API) onGB28181SendGet(ctx *gin.Context) {
	id := ctx.Param("id")
	if id == "" {
		a.writeError(ctx, http.StatusBadRequest, fmt.Errorf("invalid id"))
		return
	}
	item, err := a.GB28181.GB28181SendGet(ctx.Request.Context(), id)
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, item)
}

func (a *API) onGB28181Update(ctx *gin.Context) {
	var req defs.APIGB28181Update
	if err := jsonwrapper.Decode(&limitedreader.Reader{R: ctx.Request.Body, N: maxInboundConfigSize}, &req); err != nil {
		a.writeError(ctx, http.StatusBadRequest, err)
		return
	}
	if err := a.GB28181.GB28181Update(ctx.Request.Context(), req); err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"code": 0})
}

func (a *API) onGB28181Recording(ctx *gin.Context) {
	item, err := a.GB28181.GB28181Recording(ctx.Request.Context(), ctx.Param("id"))
	if err != nil {
		a.writeGBError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, item)
}
