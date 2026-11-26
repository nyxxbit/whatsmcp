package main

// Send guard: refuses messages to protected contacts unless an order is on file, and to some chats outside their
// allowed hours. The lists live in store/guarda_envio.json, which is local data like the rest of store/ and never in
// git: no name or number belongs in this code.
//
// The file is read again on every send, so a change applies without a restart. A broken file keeps the last good
// version in force (and says so in the log and in GET /api/guarda); "ligada": false switches the guard off.
//
//	{
//	  "ligada": true,
//	  "protegidos": [{"nome": "Fulano", "jids": ["100000000000003@lid", "5511999990003@s.whatsapp.net"]}],
//	  "janelas":    [{"nome": "grupo X", "jids": ["120363000000000001@g.us"], "das": "07:00", "ate": "20:00"}],
//	  "ordens":     [{"para": "Fulano", "ate": "2026-11-26T18:00", "fonte": "the order, word for word"}]
//	}

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

type guardaContato struct {
	Nome string   `json:"nome"`
	JIDs []string `json:"jids"`
	Das  string   `json:"das,omitempty"`
	Ate  string   `json:"ate,omitempty"`
}

type guardaOrdem struct {
	Para  string `json:"para"`
	Ate   string `json:"ate"`
	Fonte string `json:"fonte"`
}

type guardaConfig struct {
	Ligada     *bool           `json:"ligada,omitempty"`
	Protegidos []guardaContato `json:"protegidos"`
	Janelas    []guardaContato `json:"janelas"`
	Ordens     []guardaOrdem   `json:"ordens"`
}

var (
	guardaMu      sync.Mutex
	guardaUltima  *guardaConfig
	guardaErro    string
	guardaArquivo = filepath.Join("store", "guarda_envio.json")
)

// carregaGuarda returns the config in force and the reading problem, if any. With no file ever read, nil (guard off).
func carregaGuarda() (*guardaConfig, string) {
	guardaMu.Lock()
	defer guardaMu.Unlock()
	b, err := os.ReadFile(guardaArquivo)
	if err != nil {
		if os.IsNotExist(err) && guardaUltima == nil {
			return nil, "sem arquivo"
		}
		guardaErro = err.Error()
		return guardaUltima, guardaErro
	}
	var c guardaConfig
	if err := json.Unmarshal(b, &c); err != nil {
		guardaErro = "arquivo invalido: " + err.Error()
		fmt.Println("GUARDA:", guardaErro, "(vale a ultima versao boa)")
		return guardaUltima, guardaErro
	}
	guardaUltima, guardaErro = &c, ""
	return &c, ""
}

// usuario is the user part of a JID ("5511999990003" from "5511999990003:2@s.whatsapp.net").
func usuario(jid string) string {
	u := strings.SplitN(strings.TrimSpace(jid), "@", 2)[0]
	return strings.SplitN(u, ":", 2)[0]
}

// variantes adds the Brazilian mobile number with and without the ninth digit, which WhatsApp stores either way.
func variantes(u string) []string {
	out := []string{u}
	if strings.HasPrefix(u, "55") && len(u) == 13 && u[4] == '9' {
		out = append(out, u[:4]+u[5:])
	} else if strings.HasPrefix(u, "55") && len(u) == 12 {
		out = append(out, u[:4]+"9"+u[4:])
	}
	return out
}

func casa(jids []string, usuarios map[string]bool) bool {
	for _, j := range jids {
		for _, v := range variantes(usuario(j)) {
			if usuarios[v] {
				return true
			}
		}
	}
	return false
}

func minutos(hhmm string) (int, bool) {
	t, err := time.Parse("15:04", hhmm)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func dentro(das, ate string, agora time.Time) bool {
	a, ok1 := minutos(das)
	b, ok2 := minutos(ate)
	if !ok1 || !ok2 {
		return false
	}
	m := agora.Hour()*60 + agora.Minute()
	return m >= a && m < b
}

// decideGuarda is the whole rule, kept pure so it can be tested: may a message go to any of these users now?
func decideGuarda(c *guardaConfig, usuarios map[string]bool, agora time.Time) (bool, string) {
	if c == nil || (c.Ligada != nil && !*c.Ligada) {
		return true, ""
	}
	temOrdem := func(nome string) bool {
		for _, o := range c.Ordens {
			if !strings.EqualFold(strings.TrimSpace(o.Para), strings.TrimSpace(nome)) {
				continue
			}
			ate, err := time.ParseInLocation("2006-01-02T15:04", o.Ate, agora.Location())
			if err == nil && agora.Before(ate) {
				return true
			}
		}
		return false
	}
	for _, p := range c.Protegidos {
		if casa(p.JIDs, usuarios) {
			if temOrdem(p.Nome) {
				return true, ""
			}
			return false, fmt.Sprintf("bloqueado pela guarda: %s e protegido, precisa de ordem do Gabriel registrada em %s",
				p.Nome, guardaArquivo)
		}
	}
	for _, j := range c.Janelas {
		if casa(j.JIDs, usuarios) {
			if dentro(j.Das, j.Ate, agora) || temOrdem(j.Nome) {
				return true, ""
			}
			return false, fmt.Sprintf("bloqueado pela guarda: %s so das %s as %s, fora disso precisa de ordem do Gabriel",
				j.Nome, j.Das, j.Ate)
		}
	}
	return true, ""
}

// usuariosDe is the recipient as the guard compares it: its own user and, when the store knows it, the other form
// (phone number for a @lid and @lid for a phone number), with the ninth-digit variants.
func usuariosDe(client *whatsmeow.Client, jid types.JID) map[string]bool {
	out := map[string]bool{}
	for _, v := range variantes(jid.User) {
		out[v] = true
	}
	if client != nil && client.Store != nil {
		if alt, err := client.Store.GetAltJID(context.Background(), jid); err == nil && !alt.IsEmpty() {
			for _, v := range variantes(alt.User) {
				out[v] = true
			}
		}
	}
	return out
}

// guardaPermite is what the senders call.
func guardaPermite(client *whatsmeow.Client, jid types.JID) (bool, string) {
	c, _ := carregaGuarda()
	ok, motivo := decideGuarda(c, usuariosDe(client, jid), time.Now())
	if !ok {
		fmt.Println("GUARDA:", motivo, "("+jid.String()+")")
	}
	return ok, motivo
}

// handleGuarda answers GET /api/guarda (state of the guard) and GET /api/guarda?para=<jid or number>&hora=HH:MM
// (would a message go there now, or at that time today?), without sending anything.
func handleGuarda(client *whatsmeow.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		c, problema := carregaGuarda()
		para := strings.TrimSpace(r.URL.Query().Get("para"))
		if para == "" {
			ligada := c != nil && (c.Ligada == nil || *c.Ligada)
			resp := map[string]any{"ligada": ligada, "arquivo": guardaArquivo, "problema": problema}
			if c != nil {
				nomes := []string{}
				for _, p := range c.Protegidos {
					nomes = append(nomes, p.Nome)
				}
				resp["protegidos"], resp["janelas"], resp["ordens"] = nomes, len(c.Janelas), len(c.Ordens)
			}
			json.NewEncoder(w).Encode(resp)
			return
		}
		jid := types.JID{User: para, Server: types.DefaultUserServer}
		if strings.Contains(para, "@") {
			p, err := types.ParseJID(para)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				json.NewEncoder(w).Encode(map[string]any{"success": false, "message": err.Error()})
				return
			}
			jid = p
		}
		agora := time.Now()
		if h := r.URL.Query().Get("hora"); h != "" {
			if m, ok := minutos(h); ok {
				agora = time.Date(agora.Year(), agora.Month(), agora.Day(), m/60, m%60, 0, 0, agora.Location())
			}
		}
		ok, motivo := decideGuarda(c, usuariosDe(client, jid), agora)
		json.NewEncoder(w).Encode(map[string]any{"permitido": ok, "motivo": motivo, "hora": agora.Format("15:04")})
	}
}
