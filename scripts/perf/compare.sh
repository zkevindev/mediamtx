#!/bin/sh
# Run inside a disposable directory containing stock, fusion and the two readers.
set -eu
[ -f input.mp4 ] || ffmpeg -nostdin -hide_banner -loglevel error -f lavfi -i testsrc2=size=1280x720:rate=25 -f lavfi -i sine=frequency=440:sample_rate=48000 -t 30 -c:v libx264 -preset veryfast -threads 4 -pix_fmt yuv420p -g 50 -keyint_min 50 -sc_threshold 0 -bf 0 -b:v 3M -maxrate 3M -bufsize 3M -c:a aac -b:a 96k -ac 2 input.mp4
for round in 1 2; do
 if [ "$round" = 1 ]; then engines="stock fusion"; else engines="fusion stock"; fi
 for spec in rtsp:rtsp:1:128 rtmp:rtmp:1:128 rtsp:rtmp:1:128 rtsp:rtsp,rtmp:4:128; do
  python3 bench.py "round$round" "$spec" $engines
 done
 python3 hls.py "hls$round" 64 $engines
 for proto in rtc srt; do
  for engine in $engines; do
   python3 transport.py "round$round:$engine:$proto:16:6"
  done
 done
done
python3 verify.py
