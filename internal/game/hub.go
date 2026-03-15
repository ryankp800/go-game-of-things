package game

import (
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"sync"

	ws "github.com/ryankp800/go-game-of-things/internal/ws"
)

// Hub manages all active rooms and routes WebSocket messages.
type Hub struct {
	mu      sync.RWMutex
	rooms   map[string]*Room
	clients map[*ws.Client]*Room // which room each client is in
}

func NewHub() *Hub {
	return &Hub{
		rooms:   make(map[string]*Room),
		clients: make(map[*ws.Client]*Room),
	}
}

// Run is a no-op placeholder; rooms are managed inline.
func (h *Hub) Run() {}

// HandleMessage dispatches inbound WebSocket messages.
func (h *Hub) HandleMessage(client *ws.Client, msg ws.InboundMessage) {
	switch msg.Type {
	case "join":
		h.handleJoin(client, msg.Payload)
	case "start_game":
		h.handleStartGame(client, msg.Payload)
	case "submit_answer":
		h.handleSubmitAnswer(client, msg.Payload)
	case "reveal_next":
		h.handleRevealNext(client)
	case "submit_guess":
		h.handleSubmitGuess(client, msg.Payload)
	case "next_round":
		h.handleNextRound(client)
	case "custom_prompt":
		h.handleCustomPrompt(client, msg.Payload)
	default:
		log.Printf("unknown message type: %s", msg.Type)
	}
}

// Unregister removes a client from their room.
func (h *Hub) Unregister(client *ws.Client) {
	h.mu.Lock()
	room := h.clients[client]
	delete(h.clients, client)
	h.mu.Unlock()

	if room == nil {
		return
	}

	room.RemovePlayer(client.ID)
	h.broadcastState(room)

	// clean up empty rooms
	h.mu.Lock()
	if len(room.ActivePlayers()) == 0 {
		delete(h.rooms, room.Code)
	}
	h.mu.Unlock()
}

// --- Message handlers ---

type joinPayload struct {
	RoomCode   string `json:"roomCode"`
	PlayerName string `json:"playerName"`
}

func (h *Hub) handleJoin(client *ws.Client, raw json.RawMessage) {
	var p joinPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.PlayerName == "" {
		client.Send(errMsg("Invalid join payload"))
		return
	}

	h.mu.Lock()
	var room *Room
	if p.RoomCode == "" || p.RoomCode == "new" {
		// create a new room
		code := h.generateCode()
		room = newRoom(code)
		h.rooms[code] = room
	} else {
		var ok bool
		room, ok = h.rooms[p.RoomCode]
		if !ok {
			h.mu.Unlock()
			client.Send(errMsg("Room not found: " + p.RoomCode))
			return
		}
	}
	h.clients[client] = room
	h.mu.Unlock()

	// assign client ID using room code + random suffix
	client.ID = fmt.Sprintf("%s-%06d", room.Code, rand.Intn(1000000))
	client.RoomID = room.Code

	player, ok := room.AddPlayer(client, p.PlayerName)
	if !ok {
		client.Send(errMsg("Name already taken in this room"))
		return
	}
	_ = player

	h.broadcastState(room)
}

type startGamePayload struct {
	Rounds int `json:"rounds"`
}

func (h *Hub) handleStartGame(client *ws.Client, raw json.RawMessage) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	var p startGamePayload
	json.Unmarshal(raw, &p)

	if room.HostID != client.ID {
		client.Send(errMsg("Only the host can start the game"))
		return
	}

	if len(room.ActivePlayers()) < 2 {
		client.Send(errMsg("Need at least 2 players to start"))
		return
	}

	if !room.StartGame(p.Rounds) {
		client.Send(errMsg("Game already in progress"))
		return
	}

	h.broadcastState(room)
}

type submitAnswerPayload struct {
	Text string `json:"text"`
}

func (h *Hub) handleSubmitAnswer(client *ws.Client, raw json.RawMessage) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	var p submitAnswerPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.Text == "" {
		client.Send(errMsg("Answer text is required"))
		return
	}

	allIn, ok := room.SubmitAnswer(client.ID, p.Text)
	if !ok {
		client.Send(errMsg("Cannot submit answer right now"))
		return
	}

	h.broadcastState(room)
	_ = allIn // state already updated by SubmitAnswer
}

func (h *Hub) handleRevealNext(client *ws.Client) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	_, ok := room.RevealNext(client.ID)
	if !ok {
		client.Send(errMsg("Cannot reveal right now"))
		return
	}

	h.broadcastState(room)
}

type submitGuessPayload struct {
	AnswerIdx int    `json:"answerIdx"`
	PlayerID  string `json:"playerId"`
}

func (h *Hub) handleSubmitGuess(client *ws.Client, raw json.RawMessage) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	var p submitGuessPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		client.Send(errMsg("Invalid guess payload"))
		return
	}

	allDone, ok := room.SubmitGuess(client.ID, p.AnswerIdx, p.PlayerID)
	if !ok {
		client.Send(errMsg("Cannot submit guess right now"))
		return
	}

	if allDone {
		room.TallyScores()
	}

	h.broadcastState(room)
}

func (h *Hub) handleNextRound(client *ws.Client) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	if room.HostID != client.ID {
		client.Send(errMsg("Only the host can advance rounds"))
		return
	}

	room.NextRound()
	h.broadcastState(room)
}

type customPromptPayload struct {
	Text string `json:"text"`
}

func (h *Hub) handleCustomPrompt(client *ws.Client, raw json.RawMessage) {
	room := h.clientRoom(client)
	if room == nil {
		return
	}

	if room.HostID != client.ID {
		client.Send(errMsg("Only the host can add prompts"))
		return
	}

	var p customPromptPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.Text == "" {
		client.Send(errMsg("Prompt text is required"))
		return
	}

	room.AddCustomPrompt(p.Text)
	client.Send(ws.OutboundMessage{Type: "info", Payload: map[string]string{"message": "Custom prompt added"}})
}

// --- Helpers ---

func (h *Hub) clientRoom(client *ws.Client) *Room {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.clients[client]
}

// broadcastState sends the current game state to every active player in the room.
func (h *Hub) broadcastState(room *Room) {
	for _, player := range room.ActivePlayers() {
		if player.Client == nil {
			continue
		}
		view := room.BuildStateView(player.ID)
		player.Client.Send(ws.OutboundMessage{
			Type:    "state_update",
			Payload: view,
		})
	}
}

func errMsg(msg string) ws.OutboundMessage {
	return ws.OutboundMessage{
		Type:    "error",
		Payload: map[string]string{"message": msg},
	}
}

// generateCode generates a unique 4-letter room code. Caller must hold h.mu.
func (h *Hub) generateCode() string {
	const letters = "ABCDEFGHJKLMNPQRSTUVWXYZ" // no I or O to avoid confusion
	for {
		b := make([]byte, 4)
		for i := range b {
			b[i] = letters[rand.Intn(len(letters))]
		}
		code := string(b)
		if _, exists := h.rooms[code]; !exists {
			return code
		}
	}
}
