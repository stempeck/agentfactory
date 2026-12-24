package decision

import (
	"encoding/json"
	"fmt"

	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	SourceMail     = "mail"
	SourceBranches = "branches"
	SourcePRs      = "prs"
	SourceAgents   = "agents"
)

const (
	SourceStateOK    = "ok"
	SourceStateError = "error"
)

type Backlog struct {
	Mail     int `json:"mail"`
	Branches int `json:"branches"`
	Bytes    int `json:"bytes"`
}

type SweepRecord struct {
	V               int               `json:"v"`
	MailThrough     string            `json:"mail_through"`
	MailAtCursor    []string          `json:"mail_at_cursor"`
	ThreadsThrough  string            `json:"threads_through"`
	ThreadsAtCursor []string          `json:"threads_at_cursor"`
	Heads           map[string]string `json:"heads"`
	PRsThrough      string            `json:"prs_through"`
	Sources         map[string]string `json:"sources"`
	Backlog         Backlog           `json:"backlog"`
}

const sweepTitle = "decision sweep"

func EncodeSweep(rec SweepRecord) (string, error) {
	rec.V = Version
	if rec.MailAtCursor == nil {
		rec.MailAtCursor = []string{}
	}
	if rec.ThreadsAtCursor == nil {
		rec.ThreadsAtCursor = []string{}
	}
	if rec.Heads == nil {
		rec.Heads = map[string]string{}
	}
	if rec.Sources == nil {
		rec.Sources = map[string]string{}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return "", fmt.Errorf("encoding sweep record: %w", err)
	}
	return string(b), nil
}

func DecodeSweep(description string) (SweepRecord, error) {
	var rec SweepRecord
	if err := json.Unmarshal([]byte(description), &rec); err != nil {
		return SweepRecord{}, fmt.Errorf("undecodable sweep record: %w", err)
	}
	if rec.V != Version {
		return SweepRecord{}, fmt.Errorf("sweep record version %d, want %d", rec.V, Version)
	}
	return rec, nil
}

func SweepParams(rec SweepRecord) (issuestore.CreateParams, error) {
	desc, err := EncodeSweep(rec)
	if err != nil {
		return issuestore.CreateParams{}, err
	}
	return issuestore.CreateParams{
		Title:       sweepTitle,
		Description: desc,
		Assignee:    Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{LabelSweep},
	}, nil
}
