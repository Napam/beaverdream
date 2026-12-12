package skills

// audioReference is the audio skill: how a page adds music from the
// beaverdream/audio module, and how to write a song as data for it.
// audio_test.go runs the module itself: the parser, compiler, scheduler and
// gesture gate on a fake clock, the instrument table and custom rows, a
// malformed song, the mix, mood, cues and stop, and that an idle player and
// repeated gestures allocate no extra context or timer. Change both together.
const audioReference = `AUDIO: music for the page, imported from beaverdream/audio.
One-shot sounds (a coin, a hit, an explosion) belong to feel and its zzfx
synth. You write a song as plain data; the player keeps time, waits for a
gesture, never stacks two loops and mixes under a limiter.

  import { createMusic } from 'beaverdream/audio'

  const music = createMusic()
  // createMusic({ sounds: { name: row } }) adds or overrides instrument rows.

  const SONG = {
    key: 'D', scale: 'dorian', bpm: 100,
    beat: 2, bar: 4,        // steps per beat, beats per bar
    swing: 0,               // 0 to 0.5 delays every second step
    tracks: {
      bass: { sound: 'bass', octave: 2 },
      lead: { sound: 'pluck', octave: 4, mood: 0.3 },  // plays while music.mood is at least 0.3
      kick: {}, hat: { mood: 0.6 }                     // a drum's sound is its track's name
    },
    sections: {
      A: { chords: [0, 3, 4, 0],
        bass: 'c0 . . c0 c2 . c0 .',
        lead: '0 . 2 4 2 - . . | 4 3 2 - c0 - . .',
        kick: 'x . . . x x . .', hat: 'x x~ x x~ x x~ x x~' },
      B: { chords: [2, 6, 2, 4], lead: '4 - - 3 2 - . .' }
    },
    form: 'AABA'
  }

  music.play(SONG)

That song shows the shape only. Write each world its own tune: the world's
mood picks the scale, tempo, meter, chords and groove, and the page keeps the
parts it needs.

TOKENS: one per step, spaces between. | marks bars and is ignored.
  .         rest
  -         hold the note before one more step
  0 2 -1 9  a scale degree from the track's octave; 7 is an octave up
  c0 c1 c2  this bar's chord: root, third, fifth, repeating by octaves
  C  C7     the whole chord, or it with a seventh, voiced close
  x         a drum hit, or the chord root on a pitched track
  a+b       notes at once
  # b       a semitone up or down after a note: 4#, c1b
  ! ~       loud or soft: x!, x~
A pattern loops inside its section. A section lasts as many bars as it has
chords, its longest pattern, or bars: n. chords holds one scale degree a bar.
music.SCALES lists the pitch sets and music.SOUNDS the built-in rows. An
instrument row sets wave, cutoff, gain, attack, decay, sustain, release and
optionally detune; hz with to sweeps one pitch, noise plays high-passed hiss.

SETUP: one player per page, created beside the page setup. Call play from
setup or a transition (a level start, a boss, a menu leaving), never from the
frame loop. Nothing sounds before the visitor clicks or presses a key; the
first gesture starts the song that was requested. Call play again when the
scene changes; a song that already plays changes nothing, another takes over
at the next bar line, and stop() then play() starts from the top.
  music.cue('B')       // move to that section at the next bar line
  music.mood = 0.6     // tracks with mood at or below this play
  music.muted = true   // then music.level(); volume works the same way

CHECK: music.check(SONG) lists every problem, and a malformed song still
plays: an unknown note rests, an unknown sound falls back to keys, and each
problem is thrown once as a page error so it reaches you. music.events(SONG,
step) lists what starts on a step, without sound, for lights or a pulse.

MUTE: flip music.muted and call music.level(). When feel is on the page flip
fx.muted too, so one switch silences both. Save the choice with
bd.save('muted', ...) and restore it on load. Skip the M key while the
visitor types in the form.

COMPOSE: start from the world's mood, not from a preset. Pick a scale and
tempo (60 to 80 calm, 120 to 140 action; bar: 3 sways), one chord a bar, the
root on beat one of the bass, then a 2 to 5 note motif repeated and varied and
landing on the root. One register per part, three or four parts, and a B
section that thins out or climbs. Copy a SOUNDS row and change one number at
a time. The mix is quiet on purpose, so sound effects sit on top.
`
