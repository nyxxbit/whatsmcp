package main

import (
	"testing"
	"time"
)

// Fictitious numbers only, as everywhere in this repo's tests.
func cfgTeste() *guardaConfig {
	return &guardaConfig{
		Protegidos: []guardaContato{{Nome: "Fulano", JIDs: []string{"100000000000003@lid", "5511999990003@s.whatsapp.net"}}},
		Janelas:    []guardaContato{{Nome: "grupo X", JIDs: []string{"120363000000000001@g.us"}, Das: "07:00", Ate: "20:00"}},
	}
}

func usuarios(us ...string) map[string]bool {
	m := map[string]bool{}
	for _, u := range us {
		m[u] = true
	}
	return m
}

var hoje = time.Date(2026, 11, 26, 15, 0, 0, 0, time.Local)

func TestProtegidoSemOrdemNaoSai(t *testing.T) {
	if ok, motivo := decideGuarda(cfgTeste(), usuarios("100000000000003"), hoje); ok || motivo == "" {
		t.Fatalf("protected without an order went through: %v %q", ok, motivo)
	}
}

func TestProtegidoPeloNumeroSemONonoDigito(t *testing.T) {
	if ok, _ := decideGuarda(cfgTeste(), usuarios("551199990003"), hoje); ok {
		t.Fatal("the number without the ninth digit escaped the guard")
	}
}

func TestOrdemValidaLiberaEVencidaNao(t *testing.T) {
	c := cfgTeste()
	c.Ordens = []guardaOrdem{{Para: "fulano", Ate: "2026-11-26T15:30", Fonte: "teste"}}
	if ok, _ := decideGuarda(c, usuarios("5511999990003"), hoje); !ok {
		t.Fatal("a valid order did not release the send")
	}
	if ok, _ := decideGuarda(c, usuarios("5511999990003"), hoje.Add(time.Hour)); ok {
		t.Fatal("an expired order still released the send")
	}
}

func TestJanelaDoGrupo(t *testing.T) {
	g := usuarios("120363000000000001")
	if ok, _ := decideGuarda(cfgTeste(), g, hoje); !ok {
		t.Fatal("the group was blocked inside its hours")
	}
	noite := time.Date(2026, 11, 26, 21, 0, 0, 0, time.Local)
	if ok, _ := decideGuarda(cfgTeste(), g, noite); ok {
		t.Fatal("the group went through outside its hours")
	}
	c := cfgTeste()
	c.Ordens = []guardaOrdem{{Para: "grupo X", Ate: "2026-11-26T23:00", Fonte: "RDO depois das 22:30"}}
	if ok, _ := decideGuarda(c, g, noite); !ok {
		t.Fatal("an order did not release the group after hours")
	}
}

func TestOutrosContatosEGuardaDesligada(t *testing.T) {
	if ok, _ := decideGuarda(cfgTeste(), usuarios("5511999990009"), hoje); !ok {
		t.Fatal("a contact outside the lists was blocked")
	}
	if ok, _ := decideGuarda(nil, usuarios("100000000000003"), hoje); !ok {
		t.Fatal("no file must mean no guard")
	}
	desligada := false
	c := cfgTeste()
	c.Ligada = &desligada
	if ok, _ := decideGuarda(c, usuarios("100000000000003"), hoje); !ok {
		t.Fatal("ligada=false did not switch the guard off")
	}
}
