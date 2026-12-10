// RTLAMR - An rtl-sdr receiver for smart meters operating in the 900MHz ISM band.
// Copyright (C) 2015 Douglas Hall
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <http://www.gnu.org/licenses/>.

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/bemasher/rtlamr/helper"
	"github.com/bemasher/rtlamr/protocol"
	"github.com/bemasher/rtltcp"
	"github.com/bemasher/rtltcp/si"

	_ "github.com/bemasher/rtlamr/idm"
	_ "github.com/bemasher/rtlamr/netidm"
	_ "github.com/bemasher/rtlamr/r900"
	_ "github.com/bemasher/rtlamr/r900bcd"
	_ "github.com/bemasher/rtlamr/scm"
	_ "github.com/bemasher/rtlamr/scmplus"
)

var rcvr Receiver

// mqttCh queues decoded messages for the background MQTT publisher.
var mqttCh chan<- []byte

const (
	// rtl_tcp may still be starting; retry the connection before giving up.
	connectRetries    = 3
	connectRetryDelay = 20 * time.Second
)

// errSingleDone stops the receiver once -single has heard from every meter.
// It is a normal exit, not a failure.
var errSingleDone = errors.New("single: received messages from all meters")

type Receiver struct {
	rtltcp.SDR
	flags SdrFlags

	d  protocol.Decoder
	fc protocol.FilterChain

	ctx  context.Context
	canc context.CancelCauseFunc
	wg   *sync.WaitGroup
}

func (rcvr *Receiver) NewReceiver(ctx context.Context) {
	rcvr.ctx, rcvr.canc = context.WithCancelCause(ctx)

	rcvr.wg = &sync.WaitGroup{}

	rcvr.d = protocol.NewDecoder()

	// If the msgtype "all" is given alone, register and use scm, scm+, idm and r900.
	if _, all := msgType["all"]; all && len(msgType) == 1 {
		delete(msgType, "all")
		msgType["scm"] = true
		msgType["scm+"] = true
		msgType["idm"] = true
		msgType["r900"] = true
	}

	// For each given msgType, register it with the decoder.
	for name := range msgType {
		p, err := protocol.NewParser(name, *symbolLength)
		if err != nil {
			rcvr.canc(fmt.Errorf("protocol.NewParser: %w", err))
			return
		}

		rcvr.d.RegisterProtocol(p)
	}

	// Allocate the internal buffers of the decoder.
	rcvr.d.Allocate()

	// Resolve -server flag address.
	addr, err := net.ResolveTCPAddr("tcp", rcvr.flags.ServerAddr)
	if err != nil {
		rcvr.canc(fmt.Errorf("rcvr.Connect: net.ResolveTCPAddr: %w", err))
		return
	}

	// Connect to spectrum server.
	if err := rcvr.Connect(addr); err != nil {
		rcvr.canc(fmt.Errorf("rcvr.Connect: %w", err))
		return
	}

	if err := rcvr.HandleFlags(); err != nil {
		rcvr.canc(fmt.Errorf("rcvr.HandleFlags: %w", err))
		return
	}

	cfg := rcvr.d.Cfg

	gainFlagSet := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "centerfreq":
			cfg.CenterFreq = uint32(rcvr.flags.CenterFreq)
		case "samplerate":
			cfg.SampleRate = int(rcvr.flags.SampleRate)
		case "gainbyindex", "tunergainmode", "tunergain", "agcmode":
			gainFlagSet = true
		case "unique":
			if f.Value.String() == "true" {
				rcvr.fc.Add(NewUniqueFilter())
			}
		case "filterid":
			rcvr.fc.Add(meterID)
		case "filtertype":
			rcvr.fc.Add(meterType)
		}
	})

	rcvr.SetCenterFreq(cfg.CenterFreq)
	rcvr.SetSampleRate(uint32(cfg.SampleRate))

	if !gainFlagSet {
		// If no gain flags provided, enable automatic tuner gain.
		// rtltcp previously handled this differently, flipping to keep expected behavior.
		if err := rcvr.SetGainMode(false); err != nil {
			rcvr.canc(fmt.Errorf("rcvr.SetGainMode: %w", err))
			return
		}
	}

	rcvr.d.Cfg = cfg
	rcvr.d.Log()

	// Tell the user how many gain settings were reported by rtl_tcp.
	slog.Info("rtl_tcp", "GainCount", rcvr.SDR.Info.GainCount)
}

type SdrFlags struct {
	ServerAddr     string
	CenterFreq     si.ScientificNotation
	SampleRate     si.ScientificNotation
	TunerGainMode  bool
	TunerGain      float64
	FreqCorrection int
	TestMode       bool
	AgcMode        bool
	DirectSampling bool
	OffsetTuning   bool
	RtlXtalFreq    uint
	TunerXtalFreq  uint
	GainByIndex    uint
}

// Registers command line flags for rtltcp commands.
func (rcvr *Receiver) RegisterFlags() {
	flag.StringVar(&rcvr.flags.ServerAddr, "server", "127.0.0.1:1234", "address or hostname of rtl_tcp instance")
	flag.Var(&rcvr.flags.CenterFreq, "centerfreq", "center frequency to receive on")
	flag.Lookup("centerfreq").DefValue = "100M"
	flag.Var(&rcvr.flags.SampleRate, "samplerate", "sample rate")
	flag.Lookup("samplerate").DefValue = "2.4M"
	flag.BoolVar(&rcvr.flags.TunerGainMode, "tunergainmode", false, "tuner gain, true=manual, false=automatic")
	flag.Float64Var(&rcvr.flags.TunerGain, "tunergain", 0.0, "set tuner gain in dB")
	flag.IntVar(&rcvr.flags.FreqCorrection, "freqcorrection", 0, "frequency correction in ppm")
	flag.BoolVar(&rcvr.flags.TestMode, "testmode", false, "enable/disable test mode")
	flag.BoolVar(&rcvr.flags.AgcMode, "agcmode", false, "enable/disable rtl agc")
	flag.BoolVar(&rcvr.flags.DirectSampling, "directsampling", false, "enable/disable direct sampling")
	flag.BoolVar(&rcvr.flags.OffsetTuning, "offsettuning", false, "enable/disable offset tuning")
	flag.UintVar(&rcvr.flags.RtlXtalFreq, "rtlxtalfreq", 0, "set rtl xtal frequency")
	flag.UintVar(&rcvr.flags.TunerXtalFreq, "tunerxtalfreq", 0, "set tuner xtal frequency")
	flag.UintVar(&rcvr.flags.GainByIndex, "gainbyindex", 0, "set gain by index")
}

// Parses flags and executes commands associated with each flag. Should only
// be called once connected to rtl_tcp.
func (rcvr *Receiver) HandleFlags() (err error) {
	// Catch any errors panicked while visiting flags.
	defer func() {
		if r := recover(); r != nil {
			err = r.(error)
		}
	}()

	flag.CommandLine.Visit(func(f *flag.Flag) {
		var err error
		switch f.Name {
		case "centerfreq":
			err = rcvr.SetCenterFreq(uint32(rcvr.flags.CenterFreq))
		case "samplerate":
			err = rcvr.SetSampleRate(uint32(rcvr.flags.SampleRate))
		case "tunergainmode":
			err = rcvr.SetGainMode(rcvr.flags.TunerGainMode)
		case "tunergain":
			err = rcvr.SetGain(uint32(rcvr.flags.TunerGain * 10.0))
		case "freqcorrection":
			err = rcvr.SetFreqCorrection(int32(rcvr.flags.FreqCorrection))
		case "testmode":
			err = rcvr.SetTestMode(rcvr.flags.TestMode)
		case "agcmode":
			err = rcvr.SetAGCMode(rcvr.flags.AgcMode)
		case "directsampling":
			err = rcvr.SetDirectSampling(rcvr.flags.DirectSampling)
		case "offsettuning":
			err = rcvr.SetOffsetTuning(rcvr.flags.OffsetTuning)
		case "rtlxtalfreq":
			err = rcvr.SetRTLXtalFreq(uint32(rcvr.flags.RtlXtalFreq))
		case "tunerxtalfreq":
			err = rcvr.SetTunerXtalFreq(uint32(rcvr.flags.TunerXtalFreq))
		case "gainbyindex":
			err = rcvr.SetGainByIndex(uint32(rcvr.flags.GainByIndex))
		}

		// If we encounter an error, panic to catch in parent scope.
		if err != nil {
			panic(err)
		}
	})

	return
}

func (rcvr *Receiver) Close() {
	rcvr.wg.Wait()
	rcvr.SDR.Close()
}

func (rcvr *Receiver) Run() {
	rcvr.wg.Add(3)

	sampleBuf := &bytes.Buffer{}

	// Allocate a channel of blocks.
	blockCh := make(chan []byte)

	// Make maps for tracking messages spanning sample blocks.
	prev := map[protocol.Digest]bool{}
	next := map[protocol.Digest]bool{}

	go func() {
		defer rcvr.wg.Done()
		<-rcvr.ctx.Done()
		// Consume any in-flight blocks.
		for range blockCh {
		}
	}()

	// Read and send sample blocks to the decoder.
	go func() {
		defer rcvr.canc(nil)
		defer close(blockCh)
		defer rcvr.wg.Done()

		tick := time.Tick(time.Second)

		bytesRead := 0

		for {
			block := make([]byte, rcvr.d.Cfg.BlockSize2)

			err := rcvr.SetDeadline(time.Now().Add(5 * time.Second))
			if err != nil {
				rcvr.canc(fmt.Errorf("rcvr.SetDeadline: %w", err))
				return
			}

			// Read new sample block.
			for offset := 0; offset < len(block); {
				var n int

				n, err = rcvr.Read(block[offset:])
				if err != nil {
					rcvr.canc(fmt.Errorf("rcvr.Read: %w", err))
					return
				}

				offset += n
				bytesRead += n
			}

			select {
			case <-tick:
				// Complain if received samples are less than 90% configured rate.
				if bytesRead>>1 < (rcvr.d.Cfg.SampleRate * 9 / 10) {
					slog.Warn("not keeping up with rtl_tcp", "rate", bytesRead>>1)
				}
				bytesRead = 0
			default:
			}

			select {
			// Exit if we've been told to stop.
			case <-rcvr.ctx.Done():
				return
			case blockCh <- block: // Send the sample block.
			}
		}
	}()

	go func() {
		defer rcvr.canc(nil)
		defer rcvr.wg.Done()

		for {
			select {
			case <-rcvr.ctx.Done():
				return
			case block, ok := <-blockCh:
				if !ok {
					continue
				}

				// Clear next map for this sample block.
				for key := range next {
					delete(next, key)
				}

				// Discard the oldest block from the buffer if
				// it's full and write the new block to it.
				if sampleBuf.Len() > rcvr.d.Cfg.BufferLength<<1 {
					io.CopyN(io.Discard, sampleBuf, int64(len(block)))
				}
				sampleBuf.Write(block)

				pktFound := false

				// For each message returned
				for msg := range rcvr.d.Decode(block) {
					// If the filterchain rejects the message, skip it.
					if !rcvr.fc.Match(msg) {
						continue
					}

					// Make a new LogMessage
					var logMsg protocol.LogMessage
					logMsg.Time = time.Now()
					if s, ok := sampleWriter.(io.Seeker); ok {
						logMsg.Offset, _ = s.Seek(0, io.SeekCurrent)
					}
					logMsg.Length = sampleBuf.Len()
					logMsg.Type = msg.MsgType()
					logMsg.Message = msg

					// This should be unique enough to identify a message between blocks.
					msgDigest := protocol.NewDigest(msg)

					// Mark the message as seen for the next loop.
					next[msgDigest] = true

					// If the message was seen in the previous loop, skip it.
					if prev[msgDigest] {
						continue
					}

					// Encode the message
					err := encoder.Encode(logMsg)
					if err != nil {
						rcvr.canc(fmt.Errorf("encoder.Encode: %w", err))
						return
					}

					// Hand the message to the MQTT publisher without blocking the decoder.
					if mqttCh != nil {
						if payload, err := logMsg.MQTTJsonString(); err != nil {
							slog.Error("mqtt payload", "error", err)
						} else {
							select {
							case mqttCh <- []byte(payload):
							default:
								slog.Warn("mqtt queue full, message dropped", "meter", msg.MeterID())
							}
						}
					}

					pktFound = true
					if *single {
						if len(meterID.UintMap) == 0 {
							break
						} else {
							delete(meterID.UintMap, uint(msg.MeterID()))
						}
					}
				}

				if pktFound {
					_, err := sampleWriter.Write(sampleBuf.Bytes())
					if err != nil {
						slog.Error("error writing raw samples to file", "error", err)
						os.Exit(1)
					}
					if *single && len(meterID.UintMap) == 0 {
						rcvr.canc(errSingleDone)
						return
					}
				}

				// Swap next and previous digest maps.
				next, prev = prev, next
			}
		}
	}()
}

func init() {
	_, file, _, ok := runtime.Caller(0)
	dir := ""
	if ok {
		dir = filepath.Dir(file)
		dir = filepath.Dir(dir) + string(filepath.Separator)
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr,
		&slog.HandlerOptions{
			AddSource: true,
			ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
				if a.Key == slog.SourceKey {
					source := a.Value.Any().(*slog.Source)
					source.File = strings.TrimPrefix(filepath.FromSlash(source.File), dir)
				}
				return a
			},
		})))
}

func main() {
	os.Exit(run(context.Background()))
}

// run is main's body. Returning the exit code (rather than calling os.Exit
// here) lets the deferred cleanup below finish first, and lets a panic crash
// with its stack trace instead of being masked by an exit status.
func run(ctx context.Context) int {
	rcvr.RegisterFlags()
	RegisterFlags()
	EnvOverride()
	flag.Parse()

	if *version {
		if info, ok := debug.ReadBuildInfo(); ok {
			fmt.Printf("%+v\n", info)
		} else {
			slog.Error("could not read build info")
		}
		return 0
	}

	HandleFlags()

	// Setup signal channel for interruption.
	// I'm fairly confident shadowing is acceptable here.
	ctx, canc := signal.NotifyContext(ctx, os.Interrupt)
	defer canc()

	// Make sure sampleWriter is closed.
	defer func() {
		if c, ok := sampleWriter.(io.Closer); ok {
			slog.Info("closing sampleWriter")
			c.Close()
		}
	}()

	// Set context timeout when provided.
	if *timeLimit != 0 {
		ctx, canc = context.WithTimeout(ctx, *timeLimit)
		defer canc()
	}

	for attempt := 0; ; attempt++ {
		rcvr.NewReceiver(ctx)
		if rcvr.ctx.Err() == nil {
			break
		}
		slog.Error("rcvr.NewReceiver", "error", context.Cause(rcvr.ctx), "attempt", attempt+1)
		if attempt >= connectRetries || ctx.Err() != nil {
			return 1
		}
		select {
		case <-ctx.Done():
			return 1
		case <-time.After(connectRetryDelay):
		}
	}
	defer rcvr.Close()

	rcvr.HandleFlags()

	// MQTT is optional: only enabled when MQTT_BROKER_URL is set.
	if os.Getenv("MQTT_BROKER_URL") != "" {
		mqttCh = helper.StartPublisher(rcvr.ctx, helper.Connect(rcvr.ctx))
	}

	rcvr.Run()

	select {
	case <-ctx.Done():
		err := context.Cause(ctx)
		slog.Info("main context cancelled", "cause", err)
	case <-rcvr.ctx.Done():
		err := context.Cause(rcvr.ctx)
		slog.Info("receiver context cancelled", "cause", err)
	}

	if err := exitError(ctx, rcvr.ctx); err != nil {
		slog.Error("receiver stopped", "error", err)
		return 1
	}
	return 0
}

// exitError returns the error that stopped the receiver, or nil if it stopped
// normally: interrupted, -duration elapsed, or -single heard from every meter.
func exitError(mainCtx, rcvrCtx context.Context) error {
	cause := context.Cause(rcvrCtx)
	switch {
	case cause == nil,
		errors.Is(cause, context.Canceled),
		errors.Is(cause, errSingleDone):
		return nil
	case mainCtx.Err() != nil && cause == context.Cause(mainCtx):
		// Inherited from main's context: interrupt or -duration.
		return nil
	}
	return cause
}
