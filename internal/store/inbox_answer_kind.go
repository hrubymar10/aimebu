package store

import (
	"database/sql"
	"regexp"
	"strings"

	"github.com/goccy/go-json"
)

var leadingMention = regexp.MustCompile(`(?i)^@[a-z0-9][a-z0-9_-]*(?:@[a-z0-9_.-]+)?\s+`)

// plainAnswerText is an answer's text as the chat compares it with the options: without the "@agent" a click puts in front, whitespace collapsed.
func plainAnswerText(body string) string {
	return strings.Join(strings.Fields(leadingMention.ReplaceAllString(strings.TrimSpace(body), "")), " ")
}

// answerKindNote says, for the note of a person's answer to an agent's ask (docs/design/answers.md, rule 3), whether the answer is one of the options the
// agent offered or an answer of the person's own. It returns "" for an answer to a set of questions (the form's own text says which) and for a message that
// is not the answer of an item. The agent gets this once, with the answer, in the note's why.
func (tx *Tx) answerKindNote(messageID, body string) (string, error) {
	var askJSON, proposedJSON, questionsJSON sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT ask.ask_json,ask.proposed_answers_json,ask.open_questions_json FROM inbox_item i JOIN message ask ON ask.id=i.message_id
		WHERE i.answer_message_id=?`, messageID).Scan(&askJSON, &proposedJSON, &questionsJSON)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", nil
		}
		return "", err
	}
	if strings.TrimSpace(questionsJSON.String) != "" && questionsJSON.String != "null" && questionsJSON.String != "[]" {
		return "", nil
	}
	var options []string
	if proposedJSON.Valid && proposedJSON.String != "" {
		_ = json.Unmarshal([]byte(proposedJSON.String), &options)
	}
	if askJSON.Valid && askJSON.String != "" {
		var ask struct {
			Options []string `json:"options"`
		}
		_ = json.Unmarshal([]byte(askJSON.String), &ask)
		options = append(options, ask.Options...)
	}
	text := plainAnswerText(body)
	for _, option := range options {
		if strings.Join(strings.Fields(option), " ") == text {
			return "it is one of the options you offered", nil
		}
	}
	return "it is the person's own answer, not one of your options", nil
}
