package forwarder

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// 需要拋棄式資料庫：scripts/with-test-db.sh go -C gateway test ./internal/forwarder/
// 只認 TEST_DATABASE_URL，而且資料庫名稱必須是 omni_test——每個測試開頭都會清空資料表。
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set; run via scripts/with-test-db.sh")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if name := one[string](t, db, "SELECT current_database()"); name != "omni_test" {
		t.Fatalf("refusing to truncate tables in database %q", name)
	}
	exec(t, db, "TRUNCATE message_queue, turns, chats CASCADE")
	return db
}

func exec(t *testing.T, db *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func one[T any](t *testing.T, db *pgxpool.Pool, sql string, args ...any) (v T) {
	t.Helper()
	if err := db.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func newChat(t *testing.T, db *pgxpool.Pool, kind string) uuid.UUID {
	t.Helper()
	return one[uuid.UUID](t, db,
		"INSERT INTO chats (platform, external_id, kind) VALUES ('telegram', $1, $2) RETURNING id", uuid.NewString(), kind)
}

func send(t *testing.T, db *pgxpool.Pool, chat, user uuid.UUID, text string) {
	t.Helper()
	exec(t, db, `INSERT INTO message_queue (payload, status, chat_id, user_id)
		VALUES (jsonb_build_object('platform', 'telegram', 'text', $1::text), 'pending', $2, $3)`, text, chat, user)
}

// expireSilence 讓組裝中的 turn 立刻到期，不必真的等靜默窗。
func expireSilence(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	exec(t, db, "UPDATE turns SET silence_deadline = NOW() WHERE status = 'assembling'")
}

type gotTurn struct {
	ID, ChatID, ChatKind string
	Texts                []string
}

// fakeBrain 收下 /turn 並回 202。
type fakeBrain struct {
	URL   string
	turns []gotTurn
}

func newBrain(t *testing.T) *fakeBrain {
	b := &fakeBrain{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p turnPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("bad turn payload: %v", err)
		}
		g := gotTurn{ID: p.TurnID, ChatID: p.ChatID, ChatKind: p.ChatKind}
		for _, m := range p.Messages {
			var s struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(m, &s)
			g.Texts = append(g.Texts, s.Text)
		}
		b.turns = append(b.turns, g)
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(srv.Close)
	b.URL = srv.URL
	return b
}

// dispatchOne 組裝、到期、派送，並回傳 brain 收到的那個 turn。
func (b *fakeBrain) dispatchOne(t *testing.T, db *pgxpool.Pool) gotTurn {
	t.Helper()
	n := len(b.turns)
	assembleTurns(db)
	expireSilence(t, db)
	if !dispatchDueTurn(db, b.URL) || len(b.turns) != n+1 {
		t.Fatal("expected one turn to be dispatched")
	}
	return b.turns[n]
}

func wantTexts(t *testing.T, g gotTurn, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(g.Texts, want) {
		t.Errorf("turn messages = %q, want %q", g.Texts, want)
	}
}

func TestGroupBurstIsOneTurnPerChat(t *testing.T) {
	db, brain := testDB(t), newBrain(t)
	group, dm := newChat(t, db, "group"), newChat(t, db, "dm")
	alice, bob := uuid.New(), uuid.New()

	send(t, db, group, alice, "g1")
	send(t, db, dm, alice, "d1") // 同一人在私訊說的話不能混進群組
	send(t, db, group, bob, "g2")
	assembleTurns(db)
	if dispatchDueTurn(db, brain.URL) {
		t.Fatal("dispatched before the silence window ended")
	}
	send(t, db, group, alice, "g3") // 靜默窗內的後續訊息併入同一個 turn
	assembleTurns(db)
	expireSilence(t, db)
	for dispatchDueTurn(db, brain.URL) {
	}

	if len(brain.turns) != 2 {
		t.Fatalf("got %d turns, want 2", len(brain.turns))
	}
	for _, g := range brain.turns {
		if g.ChatID == group.String() {
			wantTexts(t, g, "g1", "g2", "g3")
			if g.ChatKind != "group" {
				t.Errorf("chat kind = %q", g.ChatKind)
			}
		} else {
			wantTexts(t, g, "d1")
		}
	}
}

// 一直有人講話也不能無限延後：過了 hard_deadline 就要送。
func TestHardDeadlineBeatsSilenceWindow(t *testing.T) {
	db, brain := testDB(t), newBrain(t)
	send(t, db, newChat(t, db, "dm"), uuid.New(), "a")
	assembleTurns(db)
	exec(t, db, "UPDATE turns SET hard_deadline = NOW()")
	if !dispatchDueTurn(db, brain.URL) {
		t.Fatal("turn past its hard deadline was not dispatched")
	}
}

func TestStuckTurnBlocksOnlyItsChat(t *testing.T) {
	db, brain := testDB(t), newBrain(t)
	stuck, other := newChat(t, db, "dm"), newChat(t, db, "dm")
	user := uuid.New()
	send(t, db, stuck, user, "first")
	first := brain.dispatchOne(t, db) // brain 收下後一直沒寫回結果

	send(t, db, stuck, user, "waiting")
	send(t, db, other, user, "elsewhere")
	wantTexts(t, brain.dispatchOne(t, db), "elsewhere")
	if dispatchDueTurn(db, brain.URL) {
		t.Fatal("second turn dispatched while the first is still processing")
	}

	exec(t, db, "UPDATE turns SET status = 'delivered' WHERE id = $1", first.ID)
	wantTexts(t, brain.dispatchOne(t, db), "waiting")
}

func TestCancelledReleasesMessagesFailedDoesNot(t *testing.T) {
	for status, want := range map[string][]string{
		"cancelled": {"original", "correction"},
		"failed":    {"correction"}, // 釋回可能讓毒訊息無限重試
	} {
		t.Run(status, func(t *testing.T) {
			db, brain := testDB(t), newBrain(t)
			chat, user := newChat(t, db, "dm"), uuid.New()
			send(t, db, chat, user, "original")
			first := brain.dispatchOne(t, db)
			exec(t, db, "UPDATE turns SET status = $2 WHERE id = $1", first.ID, status)
			send(t, db, chat, user, "correction")
			wantTexts(t, brain.dispatchOne(t, db), want...)
		})
	}
}

// 處理中又補一句＝更正，要求取消；群組裡別人插話、或已過 commit point 則不取消。
func TestWithdrawalRequest(t *testing.T) {
	for _, c := range []struct {
		name                   string
		sameUser, commit, want bool
	}{
		{"same user", true, false, true},
		{"someone else", false, false, false},
		{"already committed", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, brain := testDB(t), newBrain(t)
			chat, user := newChat(t, db, "group"), uuid.New()
			send(t, db, chat, user, "a")
			first := brain.dispatchOne(t, db)
			exec(t, db, "UPDATE turns SET commit_passed = $2 WHERE id = $1", first.ID, c.commit)
			if !c.sameUser {
				user = uuid.New()
			}
			send(t, db, chat, user, "b")
			assembleTurns(db)
			if got := one[bool](t, db, "SELECT cancel_requested FROM turns WHERE id = $1", first.ID); got != c.want {
				t.Errorf("cancel_requested = %v, want %v", got, c.want)
			}
		})
	}
}

const unreachable = "http://127.0.0.1:1/turn"

func wantFailureNotice(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	if s := one[string](t, db, "SELECT status || ':' || COALESCE(result, '') FROM turns"); s != "done:"+dispatchFailedReply {
		t.Errorf("turn = %q, want done with the failure notice", s)
	}
}

// brain 重建期間連不上：原訊息不能掉，等它回來再送，期間的新訊息併入同一個 turn。
func TestUnreachableBrainIsRetried(t *testing.T) {
	db, brain := testDB(t), newBrain(t)
	chat, user := newChat(t, db, "dm"), uuid.New()
	send(t, db, chat, user, "during rebuild")
	assembleTurns(db)
	expireSilence(t, db)
	if !dispatchDueTurn(db, unreachable) {
		t.Fatal("nothing dispatched")
	}
	if dispatchDueTurn(db, brain.URL) {
		t.Fatal("retried without waiting")
	}
	send(t, db, chat, user, "still there?")
	wantTexts(t, brain.dispatchOne(t, db), "during rebuild", "still there?")
}

func TestUnreachableBrainGivesUpWithNotice(t *testing.T) {
	db := testDB(t)
	send(t, db, newChat(t, db, "dm"), uuid.New(), "a")
	assembleTurns(db)
	expireSilence(t, db)
	exec(t, db, "UPDATE turns SET created_at = NOW() - make_interval(secs => $1)", dispatchGiveUpSeconds()+1)
	dispatchDueTurn(db, unreachable)
	wantFailureNotice(t, db)
}

// brain 可能已經收下：不重送（避免動作做兩次），但要通知使用者，之後的訊息照常處理。
func TestAmbiguousBrainFailureIsNotRetried(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"http 500":           func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"connection dropped": func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			db, brain := testDB(t), newBrain(t)
			srv := httptest.NewServer(h)
			defer srv.Close()
			chat, user := newChat(t, db, "dm"), uuid.New()
			send(t, db, chat, user, "a")
			assembleTurns(db)
			expireSilence(t, db)
			dispatchDueTurn(db, srv.URL)
			wantFailureNotice(t, db)

			send(t, db, chat, user, "next")
			wantTexts(t, brain.dispatchOne(t, db), "next")
		})
	}
}

// 沒有 chat_id 的訊息無法歸屬，要標 failed，不能卡住其他人。
func TestMessageWithoutChatIsDropped(t *testing.T) {
	db, brain := testDB(t), newBrain(t)
	exec(t, db, `INSERT INTO message_queue (payload, status) VALUES ('{"user_id":"+886900000000"}', 'pending')`)
	send(t, db, newChat(t, db, "dm"), uuid.New(), "ok")
	wantTexts(t, brain.dispatchOne(t, db), "ok")
	if n := one[int](t, db, "SELECT COUNT(*) FROM message_queue WHERE status = 'failed'"); n != 1 {
		t.Errorf("failed messages = %d, want 1", n)
	}
}
