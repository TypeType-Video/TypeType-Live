package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestFollowingReadsTheViewerSubscription(t *testing.T) {
	c := fakeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":{"user":{"id":"42","self":{"follower":{"followedAt":"2025-01-02T03:04:05Z"},
			"subscriptionBenefit":{"tier":"1000","purchasedWithPrime":true},
			"cumulative":{"months":14},"streak":{"months":6}}}}}`)
	})
	state, err := c.Following(context.Background(), "user-token", "somechannel")
	if err != nil {
		t.Fatal(err)
	}
	want := Subscription{Tier: "1000", Prime: true, Months: 14, Streak: 6}
	if !state.Following || state.Subscription == nil || *state.Subscription != want {
		t.Fatalf("state %+v sub %+v", state, state.Subscription)
	}
}

func TestFollowingWithoutSubscription(t *testing.T) {
	c := fakeClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":{"user":{"id":"42","self":{"follower":null,"subscriptionBenefit":null,
			"cumulative":{"months":0},"streak":null}}}}`)
	})
	state, err := c.Following(context.Background(), "user-token", "somechannel")
	if err != nil || state.Following || state.Subscription != nil {
		t.Fatalf("state %+v err %v", state, err)
	}
}

func followAndSubscription(t *testing.T, follow, subscription string) *Client {
	t.Helper()
	return fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body gqlRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if strings.Contains(body.Query, "query SelfSubscription(") {
			io.WriteString(w, subscription)
			return
		}
		if strings.Contains(body.Query, "subscription") {
			t.Errorf("follow query asks for subscription fields: %s", body.Query)
		}
		io.WriteString(w, follow)
	})
}

func TestFollowingSurvivesAFailingSubscriptionField(t *testing.T) {
	c := followAndSubscription(t,
		`{"data":{"user":{"id":"42","self":{"follower":{"followedAt":"2025-01-02T03:04:05Z"}}}}}`,
		`{"errors":[{"message":"service timeout","path":["user","self","streak"]}],"data":{"user":{"self":null}}}`)
	state, err := c.Following(context.Background(), "user-token", "somechannel")
	if err != nil || !state.Following || state.Subscription != nil {
		t.Fatalf("state %+v err %v", state, err)
	}
}

func TestFollowingFailsWhenTwitchHidesTheFollowState(t *testing.T) {
	c := followAndSubscription(t,
		`{"errors":[{"message":"service error","path":["user","self","follower"]}],"data":{"user":{"id":"42","self":null}}}`,
		`{"data":{"user":{"self":null}}}`)
	_, err := c.Following(context.Background(), "user-token", "somechannel")
	var gqlErr *GQLError
	if !errors.As(err, &gqlErr) || gqlErr.Message != "service error" {
		t.Fatalf("err %v", err)
	}
}
