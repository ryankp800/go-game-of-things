package game

import (
	"math/rand"
	"sync"
	"time"

	ws "github.com/ryankp800/go-game-of-things/internal/ws"
)

// GameState represents the current phase of the game.
type GameState string

const (
	StateLobby      GameState = "lobby"
	StateSubmitting GameState = "submitting"
	StateReading    GameState = "reading"
	StateGuessing   GameState = "guessing"
	StateScores     GameState = "scores"
)

// Player represents a connected player in a room.
type Player struct {
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	Score  int          `json:"score"`
	Active bool         `json:"active"`
	Client *ws.Client   `json:"-"`
}

// Answer is one player's response to a prompt.
type Answer struct {
	PlayerID string `json:"playerId"`
	Text     string `json:"text"`
	Revealed bool   `json:"revealed"`
}

// Guess is one player's attribution of an answer to a player.
type Guess struct {
	GuesserID string `json:"guesserId"`
	AnswerIdx int    `json:"answerIdx"`
	PlayerID  string `json:"playerId"` // who they think wrote it
}

// Round holds state for a single round of play.
type Round struct {
	Number    int       `json:"number"`
	Prompt    string    `json:"prompt"`
	Answers   []*Answer `json:"answers"`
	RevealIdx int       `json:"revealIdx"` // next index to reveal
	Guesses   []*Guess  `json:"guesses"`
}

// Room manages all state for one game session.
type Room struct {
	mu sync.RWMutex

	Code      string             `json:"code"`
	Players   map[string]*Player `json:"players"`
	JoinOrder []string           `json:"joinOrder"` // player IDs in join order
	HostID    string             `json:"hostId"`
	ReaderID  string             `json:"readerId"`
	State     GameState          `json:"state"`
	Round     *Round             `json:"round"`
	RoundNum  int                `json:"roundNum"`
	MaxRounds int                `json:"maxRounds"`
	Prompts   []string           `json:"-"` // shuffled prompts queue
}

func newRoom(code string) *Room {
	// shuffle a copy of the global prompts
	shuffled := make([]string, len(Prompts))
	copy(shuffled, Prompts)
	rand.New(rand.NewSource(time.Now().UnixNano())).Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})

	return &Room{
		Code:      code,
		Players:   make(map[string]*Player),
		JoinOrder: []string{},
		State:     StateLobby,
		MaxRounds: 5,
		Prompts:   shuffled,
	}
}

// AddPlayer adds a new player to the room. Returns false if name is taken.
func (r *Room) AddPlayer(client *ws.Client, name string) (*Player, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, p := range r.Players {
		if p.Name == name && p.Active {
			return nil, false
		}
	}

	p := &Player{
		ID:     client.ID,
		Name:   name,
		Active: true,
		Client: client,
	}
	r.Players[p.ID] = p
	r.JoinOrder = append(r.JoinOrder, p.ID)

	if r.HostID == "" {
		r.HostID = p.ID
	}

	return p, true
}

// RemovePlayer marks a player inactive and removes them from the join order.
func (r *Room) RemovePlayer(playerID string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if p, ok := r.Players[playerID]; ok {
		p.Active = false
		p.Client = nil
	}

	// remove from join order
	for i, id := range r.JoinOrder {
		if id == playerID {
			r.JoinOrder = append(r.JoinOrder[:i], r.JoinOrder[i+1:]...)
			break
		}
	}

	// reassign host if needed
	if r.HostID == playerID {
		r.HostID = ""
		for _, id := range r.JoinOrder {
			if r.Players[id].Active {
				r.HostID = id
				break
			}
		}
	}
}

// ActivePlayers returns only active players.
func (r *Room) ActivePlayers() []*Player {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []*Player
	for _, id := range r.JoinOrder {
		if p := r.Players[id]; p != nil && p.Active {
			out = append(out, p)
		}
	}
	return out
}

// StartGame transitions from lobby to submitting.
func (r *Room) StartGame(rounds int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateLobby {
		return false
	}
	if rounds > 0 {
		r.MaxRounds = rounds
	}
	r.RoundNum = 0
	r.ReaderID = r.JoinOrder[0]
	r.startNextRound()
	return true
}

// startNextRound begins a new round (caller must hold lock).
func (r *Room) startNextRound() {
	r.RoundNum++
	prompt := r.Prompts[0]
	r.Prompts = r.Prompts[1:]
	// refill if we run out
	if len(r.Prompts) == 0 {
		r.Prompts = make([]string, len(Prompts))
		copy(r.Prompts, Prompts)
		rand.New(rand.NewSource(time.Now().UnixNano())).Shuffle(len(r.Prompts), func(i, j int) {
			r.Prompts[i], r.Prompts[j] = r.Prompts[j], r.Prompts[i]
		})
	}

	r.Round = &Round{
		Number:  r.RoundNum,
		Prompt:  prompt,
		Answers: []*Answer{},
		Guesses: []*Guess{},
	}
	r.State = StateSubmitting
}

// SubmitAnswer records a player's answer. Returns true if all answers are in.
func (r *Room) SubmitAnswer(playerID, text string) (allIn bool, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateSubmitting {
		return false, false
	}
	// check not already submitted
	for _, a := range r.Round.Answers {
		if a.PlayerID == playerID {
			return false, false
		}
	}

	r.Round.Answers = append(r.Round.Answers, &Answer{
		PlayerID: playerID,
		Text:     text,
	})

	// shuffle answers so order doesn't reveal author
	rand.New(rand.NewSource(time.Now().UnixNano())).Shuffle(len(r.Round.Answers), func(i, j int) {
		r.Round.Answers[i], r.Round.Answers[j] = r.Round.Answers[j], r.Round.Answers[i]
	})

	activePlayers := 0
	for _, id := range r.JoinOrder {
		if p := r.Players[id]; p != nil && p.Active {
			activePlayers++
		}
	}

	if len(r.Round.Answers) >= activePlayers {
		r.State = StateReading
		return true, true
	}
	return false, true
}

// RevealNext reveals the next answer. Returns true if all are now revealed.
func (r *Room) RevealNext(playerID string) (allRevealed bool, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateReading || playerID != r.ReaderID {
		return false, false
	}

	idx := r.Round.RevealIdx
	if idx >= len(r.Round.Answers) {
		// all already revealed — transition to guessing
		r.State = StateGuessing
		return true, true
	}

	r.Round.Answers[idx].Revealed = true
	r.Round.RevealIdx++

	if r.Round.RevealIdx >= len(r.Round.Answers) {
		r.State = StateGuessing
		return true, true
	}
	return false, true
}

// SubmitGuess records one player's guess for a specific answer.
// Returns true if all players have submitted all their guesses.
func (r *Room) SubmitGuess(guesserID string, answerIdx int, guessedPlayerID string) (allDone bool, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateGuessing {
		return false, false
	}

	// can't guess your own answer
	if answerIdx >= 0 && answerIdx < len(r.Round.Answers) {
		if r.Round.Answers[answerIdx].PlayerID == guesserID {
			return false, false
		}
	}

	// update or add guess
	for _, g := range r.Round.Guesses {
		if g.GuesserID == guesserID && g.AnswerIdx == answerIdx {
			g.PlayerID = guessedPlayerID
			return r.checkAllGuesses(), true
		}
	}
	r.Round.Guesses = append(r.Round.Guesses, &Guess{
		GuesserID: guesserID,
		AnswerIdx: answerIdx,
		PlayerID:  guessedPlayerID,
	})
	return r.checkAllGuesses(), true
}

// checkAllGuesses returns true if every player has guessed every answer they didn't write.
// Caller must hold the lock.
func (r *Room) checkAllGuesses() bool {
	activePlayers := 0
	for _, id := range r.JoinOrder {
		if p := r.Players[id]; p != nil && p.Active {
			activePlayers++
		}
	}

	// each player needs (activePlayers - 1) guesses (one per answer they didn't write)
	expectedGuesses := activePlayers * (activePlayers - 1)
	return len(r.Round.Guesses) >= expectedGuesses
}

// TallyScores calculates scores for the round and transitions to scores state.
func (r *Room) TallyScores() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateGuessing {
		return
	}

	// For each answer, find guesses pointing to it
	for answerIdx, answer := range r.Round.Answers {
		correctGuesses := 0
		for _, g := range r.Round.Guesses {
			if g.AnswerIdx == answerIdx && g.PlayerID == answer.PlayerID {
				// guesser gets +2
				if p, ok := r.Players[g.GuesserID]; ok {
					p.Score += 2
				}
				correctGuesses++
			}
		}
		// author gets +1 if nobody guessed them
		if correctGuesses == 0 {
			if p, ok := r.Players[answer.PlayerID]; ok {
				p.Score++
			}
		}
	}

	r.State = StateScores
}

// NextRound advances to the next round or ends the game.
// Returns true if there are more rounds, false if game is over.
func (r *Room) NextRound() bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.State != StateScores {
		return false
	}

	if r.RoundNum >= r.MaxRounds {
		r.State = StateLobby
		return false
	}

	// rotate reader
	r.rotateReader()
	r.startNextRound()
	return true
}

// rotateReader advances the reader to the next active player in join order.
// Caller must hold the lock.
func (r *Room) rotateReader() {
	currentIdx := -1
	for i, id := range r.JoinOrder {
		if id == r.ReaderID {
			currentIdx = i
			break
		}
	}

	for i := 1; i <= len(r.JoinOrder); i++ {
		nextIdx := (currentIdx + i) % len(r.JoinOrder)
		nextID := r.JoinOrder[nextIdx]
		if p := r.Players[nextID]; p != nil && p.Active {
			r.ReaderID = nextID
			return
		}
	}
}

// AddCustomPrompt prepends a custom prompt to the queue.
func (r *Room) AddCustomPrompt(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Prompts = append([]string{text}, r.Prompts...)
}

// StateView is what gets broadcast to clients.
type StateView struct {
	Code       string            `json:"code"`
	State      GameState         `json:"state"`
	Players    []*PlayerView     `json:"players"`
	HostID     string            `json:"hostId"`
	ReaderID   string            `json:"readerId"`
	RoundNum   int               `json:"roundNum"`
	MaxRounds  int               `json:"maxRounds"`
	Round      *RoundView        `json:"round,omitempty"`
	MyID       string            `json:"myId"`
}

// PlayerView is the public view of a player.
type PlayerView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Active bool   `json:"active"`
}

// RoundView is the client-facing view of a round.
type RoundView struct {
	Number    int           `json:"number"`
	Prompt    string        `json:"prompt"`
	Answers   []*AnswerView `json:"answers"`
	RevealIdx int           `json:"revealIdx"`
	Guesses   []*Guess      `json:"guesses"`
}

// AnswerView is a possibly-redacted answer.
type AnswerView struct {
	PlayerID string `json:"playerId,omitempty"` // only set after guessing phase
	Text     string `json:"text,omitempty"`     // redacted until revealed
	Revealed bool   `json:"revealed"`
	Index    int    `json:"index"`
}

// BuildStateView constructs a state view for a specific player.
func (r *Room) BuildStateView(forPlayerID string) StateView {
	r.mu.RLock()
	defer r.mu.RUnlock()

	players := make([]*PlayerView, 0, len(r.JoinOrder))
	for _, id := range r.JoinOrder {
		p := r.Players[id]
		players = append(players, &PlayerView{
			ID:     p.ID,
			Name:   p.Name,
			Score:  p.Score,
			Active: p.Active,
		})
	}

	view := StateView{
		Code:      r.Code,
		State:     r.State,
		Players:   players,
		HostID:    r.HostID,
		ReaderID:  r.ReaderID,
		RoundNum:  r.RoundNum,
		MaxRounds: r.MaxRounds,
		MyID:      forPlayerID,
	}

	if r.Round != nil {
		isReader := forPlayerID == r.ReaderID
		answers := make([]*AnswerView, len(r.Round.Answers))
		for i, a := range r.Round.Answers {
			av := &AnswerView{
				Revealed: a.Revealed,
				Index:    i,
			}
			showText := a.Revealed || isReader
			showAuthor := r.State == StateScores || r.State == StateLobby

			if showText {
				av.Text = a.Text
			}
			if showAuthor {
				av.PlayerID = a.PlayerID
			}
			answers[i] = av
		}

		view.Round = &RoundView{
			Number:    r.Round.Number,
			Prompt:    r.Round.Prompt,
			Answers:   answers,
			RevealIdx: r.Round.RevealIdx,
			Guesses:   r.Round.Guesses,
		}
	}

	return view
}
