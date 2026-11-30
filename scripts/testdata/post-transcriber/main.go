package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
)

func main() {
	input := flag.String("input", "", "test WAV")
	language := flag.String("language", "", "test language")
	model := flag.String("model", "", "test model")
	flag.Parse()
	wav, err := os.ReadFile(*input)
	if err != nil || *language != "fr" || *model != "fixture-v1" || len(wav) < 44 ||
		string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" ||
		binary.LittleEndian.Uint16(wav[22:24]) != 2 || binary.LittleEndian.Uint32(wav[24:28]) != 48000 ||
		len(wav) < 12*48000*4 || len(wav) > 12*48000*4+512 {
		fmt.Fprintln(os.Stderr, "unexpected programme audio or processor contract")
		os.Exit(1)
	}
	fmt.Println(`{"cues":[{"start_ms":3000,"end_ms":6000,"text":"Bienvenue","confidence":0.52}]}`)
}
