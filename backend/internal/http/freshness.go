package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"

	"github.com/gin-gonic/gin"
	"github.com/lucasreiners/docker-cd/internal/freshness"
)

func freshnessTargets(ctx context.Context, runtime *RuntimeReader, stack string) ([]freshness.Target, error) {
	observations, err := runtime.read(ctx, stack)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(observations))
	for path := range observations {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	targets := []freshness.Target{}
	for _, path := range paths {
		o := observations[path]
		for _, c := range o.Containers {
			if c.State != "running" {
				continue
			}
			targets = append(targets, freshness.Target{Stack: path, ContainerID: c.ID, Identity: c.ImageIdentity, Unavailable: o.Error != nil || o.ObservedAt == nil})
		}
	}
	return targets, nil
}

func registerFreshness(r *gin.Engine, runtime *RuntimeReader, service *freshness.Service) {
	r.GET("/api/image-freshness", func(c *gin.Context) {
		targets, err := freshnessTargets(c.Request.Context(), runtime, "")
		if err != nil {
			c.JSON(503, gin.H{"error": "Runtime unavailable for freshness checks"})
			return
		}
		c.JSON(200, service.Snapshot(targets))
	})
	r.POST("/api/image-freshness/check", func(c *gin.Context) {
		var body struct {
			Stack string `json:"stack"`
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			c.JSON(400, gin.H{"error": "Expected an optional stack path"})
			return
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			c.JSON(400, gin.H{"error": "Expected a single request"})
			return
		}
		targets, err := freshnessTargets(c.Request.Context(), runtime, body.Stack)
		if err != nil {
			status := 503
			if errors.Is(err, errUnknownRuntimeStack) {
				status = 404
			}
			c.JSON(status, gin.H{"error": "Stack runtime unavailable"})
			return
		}
		if err := service.Start(targets, body.Stack); err != nil {
			status := 409
			if errors.Is(err, freshness.ErrLimit) {
				status = 422
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		c.JSON(202, gin.H{"status": "checking"})
	})
	r.POST("/api/image-freshness/cancel", func(c *gin.Context) { service.Cancel(); c.JSON(202, gin.H{"status": "cancellation_requested"}) })
}
