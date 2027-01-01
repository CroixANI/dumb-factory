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
	"sync"
	"sync/atomic"
	"time"

	"dumb-factory/internal/fleet"
	"dumb-factory/internal/panel"
	"dumb-factory/internal/stats"
)

const (
	StatisticsPath       = "/statistics"
	statisticsStatusPath = "/api/statistics"
	defaultPeriod        = 7
)

var statisticsPeriods = []int{defaultPeriod, 30}

type statisticsPages struct {
	schedule Schedule
	now      func() time.Time
	render   func(*statisticsSnapshot, selection) ([]byte, string, error)
	latest   atomic.Pointer[statisticsSnapshot]

	publishing sync.Mutex
	sessions   *fleet.SessionRecords
}

type statisticsSnapshot struct {
	repositories []fleet.RepositoryStatistics
	query        stats.Query
	report       stats.Report
	sessions     *fleet.SessionRecords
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
	schedule := s.statistics.schedule
	query := stats.Query{Now: s.statistics.now(), Days: defaultPeriod, Location: schedule.timeZone(), QuietStart: schedule.quietStart, QuietEnd: schedule.quietEnd}
	report := stats.Calculate(repositories, query)
	s.statistics.publishing.Lock()
	defer s.statistics.publishing.Unlock()
	s.statistics.latest.Store(&statisticsSnapshot{repositories: repositories, query: query, report: report, sessions: s.statistics.sessions})
}

func (s *Server) PublishSessions(records fleet.SessionRecords) {
	s.statistics.publishing.Lock()
	defer s.statistics.publishing.Unlock()
	s.statistics.sessions = &records
	if latest := s.statistics.latest.Load(); latest != nil {
		next := *latest
		next.sessions = &records
		s.statistics.latest.Store(&next)
	}
}

func (s *Server) serveStatistics(w http.ResponseWriter, r *http.Request) {
	snapshot := s.statistics.latest.Load()
	if snapshot == nil {
		http.Error(w, noScanYet, http.StatusServiceUnavailable)
		return
	}
	html, version, err := s.statistics.render(snapshot, newSelection(r.URL.RawQuery, snapshot.repositories))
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

func (s *Server) renderStatistics(snapshot *statisticsSnapshot, selected selection) ([]byte, string, error) {
	p := newStatisticsPage(snapshot, selected, s.statistics.schedule)
	p.InstanceID, p.Assets, p.RefreshMS = s.instanceID, assetFingerprint, RefreshInterval.Milliseconds()
	statisticsTemplate := pageTemplates().Lookup("statistics.html")
	html, err := execute(statisticsTemplate, p)
	if err != nil {
		return nil, "", err
	}
	digest := sha256.Sum256(html)
	p.Version = hex.EncodeToString(digest[:8])
	html, err = execute(statisticsTemplate, p)
	return html, p.Version, err
}
