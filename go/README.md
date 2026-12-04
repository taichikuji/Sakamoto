# Sakamoto-Go

An experimental port on `go-dot`. It only registers commands in one test
server. The Python bot, its deployment and database are untouched.

## Try the voice smoke test on Docker

Use a separate Discord developer bot, installed in your test server with the
bot and application command scopes. In a regular voice channel, grant it
Connect and Speak. Stop the Python **dev** bot first if it uses the same token.
Don't stop the production bot or reuse its token.

From the Go branch's repository root, on your VM:

```bash
docker build -t sakamoto-go-smoke ./go
export SAKAMOTO_GO_GUILD_ID=YOUR_TEST_SERVER_ID
read -rsp 'Dev bot token: ' SAKAMOTO_GO_TOKEN; echo
export SAKAMOTO_GO_TOKEN
docker run --rm --name sakamoto-go-smoke -e SAKAMOTO_GO_TOKEN -e SAKAMOTO_GO_GUILD_ID sakamoto-go-smoke
unset SAKAMOTO_GO_TOKEN
```

Wait for `Sakamoto-Go is ready`. Run `/sakamoto-go` to check the private
reply. Join the test voice channel and run `/sakamoto-go-voice`: expect a short
beep and then a disconnect. Run it a second time to check the bot can rejoin.
Stop the container with Ctrl-C when finished. Do not send the token with logs.
Neither command changes unrelated Discord commands.

## Native builds and offline checks

The default build has no voice or native library dependency. From this
directory, with Go 1.27 or newer, `go test ./...` tests it and `go run .` runs
the text-only bot with the same environment variables.

The `voicesmoke` and `daveprobe` tags need a C compiler and Discord's
[libdave 1.1.0](https://github.com/discord/libdave/releases/tag/v1.1.0%2Fcpp).
Follow [GoDave's setup](https://github.com/disgoorg/godave/tree/v0.3.0#libdave-installation)
so `pkg-config --cflags --libs dave` and the Linux loader find the library.

```sh
CGO_ENABLED=1 go test -tags voicesmoke,daveprobe ./...
CGO_ENABLED=1 go run -tags voicesmoke .
```

The tests run without credentials or network calls to Discord. They check
native DAVE session setup, audio frames, cleanup and repeated playback against
local stand-ins. They do not prove live Discord playback.
