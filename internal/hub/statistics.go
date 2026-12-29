package hub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
)

const (
	StatisticsPath       = "/statistics"
	statisticsStatusPath = "/api/statistics"
	defaultPeriod        = 7
)

var statisticsPeriods = []int{defaultPeriod, 30}

type statisticsPages struct {
	schedule     Schedule
	now          func() time.Time
	render       func([]fleet.RepositoryStatistics, selection) ([]byte, string, error)
	repositories atomic.Pointer[[]fleet.RepositoryStatistics]
}

type statisticsStatus struct {
	InstanceID string `json:"instance_id"`
	Version    string `json:"version"`
}

type selection struct {
	Days              int
	Repository        string
	Malformed         bool
	UnknownPeriod     bool
	UnknownRepository bool
}

func (s selection) Unusable() bool { return s.Malformed || s.UnknownRepository }

func newSelection(rawQuery string, repositories []fleet.RepositoryStatistics) selection {
	query, err := url.ParseQuery(rawQuery)
	s := selection{Days: defaultPeriod, Malformed: err != nil}
	if days := query.Get("days"); days != "" {
		i := slices.IndexFunc(statisticsPeriods, func(period int) bool { return fmt.Sprint(period) == days })
		if s.UnknownPeriod = i < 0; !s.UnknownPeriod {
			s.Days = statisticsPeriods[i]
		}
	}
	if name := strings.ToLower(query.Get("repository")); name != "" {
		if slices.ContainsFunc(repositories, func(r fleet.RepositoryStatistics) bool { return r.Name == name }) {
			s.Repository = name
		} else {
			s.UnknownRepository = true
		}
	}
	return s
}

func (s *Server) PublishStatistics(repositories []fleet.RepositoryStatistics) {
	s.statistics.repositories.Store(&repositories)
}

func (s *Server) serveStatistics(w http.ResponseWriter, r *http.Request) {
	repositories := s.statistics.repositories.Load()
	if repositories == nil {
		http.Error(w, noScanYet, http.StatusServiceUnavailable)
		return
	}
	html, version, err := s.statistics.render(*repositories, newSelection(r.URL.RawQuery, *repositories))
	if err != nil {
		s.warn(fmt.Errorf("statistics: %w", err))
		http.Error(w, "the statistics cannot be shown", http.StatusInternalServerError)
		return
	}
	if r.URL.Path == StatisticsPath {
		panel.WriteResponse(w, r, htmlContent, html)
		return
	}
	status, err := json.Marshal(statisticsStatus{InstanceID: s.instanceID, Version: version})
	if err != nil {
		http.Error(w, "the statistics cannot be shown", http.StatusInternalServerError)
		return
	}
	panel.WriteResponse(w, r, jsonContent, append(status, '\n'))
}

func (s *Server) renderStatistics(repositories []fleet.RepositoryStatistics, selected selection) ([]byte, string, error) {
	p := newStatisticsPage(repositories, selected, s.statistics.schedule, s.statistics.now())
	p.InstanceID, p.Assets, p.RefreshMS = s.instanceID, assetFingerprint, RefreshInterval.Milliseconds()
	html, err := execute(statisticsTemplate, p)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(html)
	p.Version = hex.EncodeToString(digest[:8])
	html, err = execute(statisticsTemplate, p)
	return html, p.Version, err
}
