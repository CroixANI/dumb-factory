package store

import (
	"context"
	"encoding/json"
	"strings"
)

type ResumeReason struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type resumeReasonReply struct {
	Version    int    `json:"version"`
	Generation string `json:"generation"`
	ID         string `json:"id"`
	ResumeReason
}

const resumeReasonFields = "version generation id code detail"

func resumeReasonFile(id string) string { return "reply-reason-" + id + ".json" }

func (d resumeDir) writeReason(req ResumeRequest, reason ResumeReason) error {
	detail := []rune(strings.ToValidUTF8(reason.Detail, "�"))
	reply := resumeReasonReply{Version: req.Version, Generation: req.Generation, ID: req.ID,
		ResumeReason: ResumeReason{Code: reason.Code, Detail: string(detail)}}
	for {
		data, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		excess := len(data) - maxResumeJSON
		if excess <= 0 || len(detail) == 0 {
			return d.write(context.Background(), resumeReasonFile(req.ID), reply, false)
		}
		detail = detail[:len(detail)-min(len(detail), excess/6+1)]
		reply.Detail = string(detail) + "…"
	}
}

func (d resumeDir) readReason(req ResumeRequest) ResumeReason {
	var reply resumeReasonReply
	if err := d.read(resumeReasonFile(req.ID), &reply, resumeReasonFields); err != nil ||
		reply.Version != req.Version || reply.Generation != req.Generation || reply.ID != req.ID {
		return ResumeReason{}
	}
	return reply.ResumeReason
}
