// Spike: in-process LLM inference in pure Go (no cgo) via goccy/go-llama.
//
// Usage: go run . -model /path/to/tiny.gguf "your prompt"
package main

import (
	"flag"
	"fmt"
	"log"
	"time"

	llama "github.com/goccy/go-llama"
)

func main() {
	modelPath := flag.String("model", "", "path to a GGUF model file")
	nCtx := flag.Int("ctx", 2048, "context size")
	nPredict := flag.Int("n", 128, "tokens to generate")
	threads := flag.Int("threads", 8, "CPU threads")
	_ = threads
	flag.Parse()
	prompt := flag.Arg(0)
	if *modelPath == "" || prompt == "" {
		log.Fatal("need -model <file> and a prompt argument")
	}

	inst, err := llama.New(
		llama.WithMemoryReserve(2<<30),
		llama.WithMaxMemory(4<<30),
	)
	if err != nil {
		log.Fatalf("engine: %v", err)
	}
	defer inst.Close()

	t0 := time.Now()
	model, err := inst.LoadModel(*modelPath)
	if err != nil {
		log.Fatalf("load model: %v", err)
	}
	defer model.Close()
	fmt.Printf("model loaded in %s\n", time.Since(t0).Round(time.Millisecond))

	ctx, err := model.NewContext(llama.ContextParams{NCtx: uint32(*nCtx)})
	if err != nil {
		log.Fatalf("context: %v", err)
	}
	defer ctx.Close()

	t1 := time.Now()
	prompted, err := model.ApplyChatTemplate([]llama.Message{
		{Role: "user", Content: prompt},
	}, "", true)
	if err != nil {
		log.Fatalf("chat template: %v", err)
	}
	res, err := ctx.Generate(prompted, llama.Params{
		NPredict:    *nPredict,
		Temperature: 0.7,
		TopP:        0.95,
	})
	if err != nil {
		log.Fatalf("generate: %v", err)
	}
	d := time.Since(t1)
	fmt.Printf("--- output (%d tok in %s, %.1f tok/s) ---\n",
		res.NDecoded, d.Round(time.Millisecond), float64(res.NDecoded)/d.Seconds())
	fmt.Println(res.Text)
}
