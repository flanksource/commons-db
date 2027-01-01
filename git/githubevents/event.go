// Package githubevents turns GitHub webhooks into an event log and the log into
// L0 caches of an account's repositories, branches, pull requests and checks.
//
// A Handler verifies a delivery and appends it to a Log, one stream per account.
// Every node reads the log and folds it into State, which Caches mirrors. The
// fold does not depend on the order or the number of times events arrive, which
// GitHub guarantees neither of, so every node comes to the same rows.
//
// What a webhook does not say, such as whether a pull request can be merged, one
// elected node reads from the API (Reconciler) and appends as an event of its
// own, so the others need not.
package githubevents

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ReconcileEvent names the events that hold what was read from the API.
const ReconcileEvent = "reconcile"

// ErrNoAccount is an event that belongs to no account, such as a ping.
var ErrNoAccount = errors.New("the event names no account")

// Event is one webhook delivery, without the headers that authenticate it.
type Event struct {
	// ID is GitHub's delivery id, which a redelivery keeps.
	ID         string    `json:"id"`
	Name       string    `json:"event"`
	Action     string    `json:"action,omitempty"`
	ReceivedAt time.Time `json:"receivedAt"`
	// Host is the GitHub host, github.com or an enterprise one.
	Host           string `json:"host"`
	OwnerID        int64  `json:"ownerId"`
	Owner          string `json:"owner,omitempty"`
	InstallationID int64  `json:"installationId,omitempty"`
	RepositoryID   int64  `json:"repositoryId,omitempty"`
	Repository     string `json:"repository,omitempty"`
	Sender         string `json:"sender,omitempty"`
	// Payload is the delivery's body, absent once compaction dropped it.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Delivery is what identifies a webhook request besides its body.
type Delivery struct {
	ID, Name, Host string
	ReceivedAt     time.Time
}

type account struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}

// envelope is the part of a payload every event has in common.
type envelope struct {
	Action     string `json:"action"`
	Repository *struct {
		ID       int64   `json:"id"`
		FullName string  `json:"full_name"`
		Owner    account `json:"owner"`
	} `json:"repository"`
	Organization *account `json:"organization"`
	Installation *struct {
		ID      int64    `json:"id"`
		Account *account `json:"account"`
	} `json:"installation"`
	Sender *account `json:"sender"`
}

// Decode reads a delivery's body as an event. One that names no account fails
// with ErrNoAccount.
func Decode(delivery Delivery, body []byte) (Event, error) {
	var common envelope
	if err := json.Unmarshal(body, &common); err != nil {
		return Event{}, fmt.Errorf("decode %s event %s: %w", delivery.Name, delivery.ID, err)
	}
	event := Event{ID: delivery.ID, Name: delivery.Name, Action: common.Action, ReceivedAt: delivery.ReceivedAt.UTC(), Host: strings.ToLower(delivery.Host), Payload: body}
	var owner account
	if common.Installation != nil {
		event.InstallationID = common.Installation.ID
		if common.Installation.Account != nil {
			owner = *common.Installation.Account
		}
	}
	if common.Organization != nil {
		owner = *common.Organization
	}
	if common.Repository != nil {
		owner = common.Repository.Owner
		event.RepositoryID, event.Repository = common.Repository.ID, common.Repository.FullName
	}
	if common.Sender != nil {
		event.Sender = common.Sender.Login
	}
	if owner.ID == 0 {
		return Event{}, fmt.Errorf("%s event %s: %w", delivery.Name, delivery.ID, ErrNoAccount)
	}
	event.OwnerID, event.Owner = owner.ID, owner.Login
	return event, nil
}

// Stream is the log stream of the event's account. It is named by the account's
// id, which a rename keeps.
func (e Event) Stream() string { return Stream(e.Host, e.OwnerID) }

// Stream is the log stream of an account.
func Stream(host string, ownerID int64) string {
	return "gh." + strings.ReplaceAll(host, ":", "_") + "." + strconv.FormatInt(ownerID, 10)
}
