"""See trial/tv. The pairing lets anyone play on the TV: it is kept in a file only this
user can read, and neither it nor the text of an error (addresses have tokens in them)
is ever printed."""

import asyncio
import json
import logging
import os
import sys
import time
from datetime import datetime
from pathlib import Path

from pyytlounge import EventListener, YtLoungeApi

STATE = Path(os.environ.get("XDG_STATE_HOME") or Path.home() / ".local/state") / "sxsw-tv-trial"
PAIRING, RESULTS = STATE / "pairing.json", STATE / "results.md"
VIDEOS = ["4Au3IGt_zPU", "u9g9Sa-Okmc"]  # two acts of 2027

quiet = logging.getLogger("quiet")  # the library logs tokens
quiet.addHandler(logging.NullHandler())
quiet.propagate = False
for name in ("pyytlounge", "asyncio"):
    logging.getLogger(name).addHandler(logging.NullHandler())
    logging.getLogger(name).propagate = False


class Heard(EventListener):
    """What the TV reports."""

    def __init__(self):
        self.state = self.video = None
        self.at = 0.0

    async def playback_state_changed(self, event):
        self.state, self.at = event.state.name, event.current_time

    async def now_playing_changed(self, event):
        self.video, self.state = event.video_id or self.video, event.state.name

    async def disconnected(self, event):
        self.state = "gone"


def note(what, result):
    line = f"- {what}: {result}"
    print("  " + line)
    with RESULTS.open("a") as f:
        f.write(line + "\n")


async def ask(text):
    return (await asyncio.to_thread(input, text)).strip()


async def yes(text):
    return (await ask(f"{text} [y/n] ")).lower().startswith("y")


async def attempt(what, call, limit=15):
    """Runs one call; its result, or None when it failed, and the seconds it took."""
    start = time.monotonic()
    try:
        ok = await asyncio.wait_for(call(), limit)
        why = "ok" if ok else "refused"
    except Exception as e:  # its text may have tokens
        ok, why = None, type(e).__name__
    took = time.monotonic() - start
    note(what, f"{why}, {took:.1f} s")
    return ok


class TV:
    def __init__(self, api, heard):
        self.api, self.heard, self.listening = api, heard, None

    async def listen(self):
        while self.api.connected():
            try:
                await self.api.subscribe()
            except asyncio.CancelledError:
                raise
            except Exception:
                await asyncio.sleep(1)

    async def connect(self, what):
        if self.listening:
            self.listening.cancel()
        if not await attempt(f"{what}: connect", self.api.connect):
            return False
        self.listening = asyncio.create_task(self.listen())
        return True

    async def until(self, state, video=None, limit=15):
        """Seconds until the TV reports the state (and the video)."""
        start = time.monotonic()
        while time.monotonic() - start < limit:
            if self.heard.state == state and video in (None, self.heard.video):
                return f"after {time.monotonic() - start:.1f} s"
            await asyncio.sleep(0.1)
        return f"not within {limit} s (last: {self.heard.state})"

    async def play(self, what, video):
        self.heard.state = self.heard.video = None
        if await attempt(f"{what}: play", lambda: self.api.play_video(video)):
            note(f"{what}: TV reports playing", await self.until("Playing", video))
        note(f"{what}: seen on the TV", "yes" if await yes("Does it play on the TV, with sound?") else "NO")

    async def close(self):
        if self.listening:
            self.listening.cancel()


async def reach(tv, what):
    """From a TV that may be off or in another app, to playing."""
    try:
        note(f"{what}: YouTube says the TV is", "online" if await tv.api.is_available() else "offline")
    except Exception as e:
        note(f"{what}: asking whether the TV is there", type(e).__name__)
    if await tv.connect(what):
        await tv.play(what, VIDEOS[0])


async def first(tv):
    print("\nOn the TV: open YouTube > Settings > Link with TV code. Leave the code on the screen.")
    code = "".join(c for c in await ask("Code: ") if c.isdigit())
    if not await attempt("Pair by code", lambda: tv.api.pair(code)):
        return print("Pairing did not work. Try once more with a new code.")
    save(tv.api)
    if not await tv.connect("YouTube open"):
        return
    await tv.play("YouTube open", VIDEOS[0])
    await tv.play("Replace it with another", VIDEOS[1])
    if await attempt("Pause", tv.api.pause):
        note("Pause: TV reports paused", await tv.until("Paused"))
    if await attempt("Resume", tv.api.play):
        note("Resume: TV reports playing", await tv.until("Playing"))
    note("State read", f"{tv.heard.state}, video {'right' if tv.heard.video == VIDEOS[1] else 'unknown or wrong'}, {tv.heard.at:.0f} s in")

    await ask("\nNow leave YouTube with the Home button, wait a few seconds, then press Enter. ")
    await reach(tv, "YouTube closed")
    await ask("\nNow turn the TV off with the remote (asleep), wait a minute, then press Enter. ")
    await reach(tv, "TV asleep")
    print("\nThat was it for today. Tomorrow: trial/tv again")


async def again(tv):
    if not PAIRING.exists():
        return print("No stored pairing here: run trial/tv first.")
    tv.api.load_auth_state(json.loads(PAIRING.read_text()))
    if not await attempt("Stored pairing: renew", tv.api.refresh_auth):
        return
    save(tv.api)
    await ask("Leave the TV as you find it (off is fine) and press Enter. ")
    await reach(tv, "Stored pairing")


def save(api):
    fd = os.open(PAIRING, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump(api.store_auth_state(), f)


class Pretend:
    """A TV that does all it is asked, except when it is asleep."""

    def __init__(self, heard):
        self.heard, self.on, self.connects = heard, False, 0

    def connected(self):
        return self.on

    async def pair(self, code):
        return True

    async def refresh_auth(self):
        return True

    async def is_available(self):
        return self.connects < 2

    async def connect(self):
        self.connects += 1
        if self.connects > 2:
            raise ConnectionError("https://example/?loungeIdToken=SECRET")
        self.on = True
        return True

    async def subscribe(self):
        await asyncio.sleep(3600)

    async def play_video(self, video):
        self.heard.video, self.heard.state = video, "Playing"
        return True

    async def pause(self):
        self.heard.state = "Paused"
        return True

    async def play(self):
        self.heard.state = "Playing"
        return True

    def store_auth_state(self):
        return {"pretend": True}

    def load_auth_state(self, data):
        pass


async def main():
    global PAIRING, RESULTS
    what = sys.argv[1] if len(sys.argv) > 1 else "first"
    if what not in ("first", "again", "forget", "dry"):
        sys.exit("want: trial/tv [again|forget|dry]")
    STATE.mkdir(parents=True, exist_ok=True, mode=0o700)
    if what == "forget":
        PAIRING.unlink(missing_ok=True)
        return print("Forgotten here. On the TV: YouTube > Settings > Linked devices.")
    if what == "dry":
        PAIRING, RESULTS = STATE / "dry-pairing.json", STATE / "dry-results.md"
    with RESULTS.open("a") as f:
        f.write(f"\n## {what}, {datetime.now():%Y-%m-%d %H:%M}\n")
    heard = Heard()
    if what == "dry":
        tv = TV(Pretend(heard), heard)
        await first(tv)
        await tv.close()
        PAIRING.unlink()
    else:
        async with YtLoungeApi("SXSW trial", heard, quiet) as api:
            tv = TV(api, heard)
            await (again if what == "again" else first)(tv)
            await tv.close()
    print(f"\nResults: {RESULTS}")


try:
    asyncio.run(main())
except (KeyboardInterrupt, EOFError):
    print("\nStopped. What was noted so far is kept.")
