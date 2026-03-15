package main

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/gorilla/websocket"
	"github.com/ryankp800/go-game-of-things/internal/game"
	ws "github.com/ryankp800/go-game-of-things/internal/ws"
)

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true // allow all origins for dev; tighten in production
	},
}

func main() {
	hub := game.NewHub()
	go hub.Run()

	http.Handle("/", http.FileServer(http.Dir("./static")))

	http.HandleFunc("/api/prompts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(game.Prompts)
	})

	http.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			log.Printf("upgrade error: %v", err)
			return
		}
		client := ws.NewClient(hub, conn)
		go client.WritePump()
		go client.ReadPump()
	})

	log.Println("Server starting on :8080")
	log.Fatal(http.ListenAndServe(":8080", nil))
}
