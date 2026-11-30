package main

import (
	"context"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// The phone only counts a linked device as active when it announces itself available, the way an
// opened WhatsApp Web tab does; receiving and sending messages does not count. Without this the
// device kept "last active" at the pairing time, and WhatsApp warned "Logging out in 2 days".
const intervaloPresenca = 12 * time.Hour

// marcaAtivo goes available for a few seconds and back, so the phone keeps notifying in between.
func marcaAtivo(c *whatsmeow.Client) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := c.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return err
	}
	time.Sleep(10 * time.Second)
	return c.SendPresence(ctx, types.PresenceUnavailable)
}

// presencaLoop marks the device active about a minute after start and then every intervaloPresenca,
// retrying each minute while the connection is down.
func presencaLoop(c *whatsmeow.Client) {
	var ultima time.Time
	for range time.Tick(time.Minute) {
		if time.Since(ultima) < intervaloPresenca || !c.IsLoggedIn() {
			continue
		}
		agora := time.Now().Format("2006-01-02 15:04:05")
		if err := marcaAtivo(c); err != nil {
			fmt.Println(agora, "[bridge] presence: failed:", err)
			continue
		}
		ultima = time.Now()
		fmt.Println(agora, "[bridge] presence: available for 10 s, so the phone sees this device as active")
	}
}
