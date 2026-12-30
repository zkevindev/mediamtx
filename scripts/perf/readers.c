// One libavformat session per viewer. Start and stop sampling with a newline.
#include <libavcodec/avcodec.h>
#include <libavformat/avformat.h>
#include <libavutil/time.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct {
  char url[256];
  int delay, verify;
  atomic_long opened, key, first, video, audio, bytes, decoded, errors;
} Viewer;
static atomic_int phase;

static void *run(void *param) {
  Viewer *v = param;
  AVFormatContext *fmt = NULL;
  AVCodecContext *dec = NULL;
  AVFrame *frame = av_frame_alloc();
  AVPacket *pkt = av_packet_alloc();
  AVDictionary *opts = NULL;
  av_dict_set(&opts, "rtsp_transport", "tcp", 0);
  av_dict_set(&opts, "rw_timeout", "10000000", 0);
  av_dict_set(&opts, "rtmp_buffer", "100", 0);
  av_usleep(v->delay);
  int64_t t0 = av_gettime_relative();
  if (avformat_open_input(&fmt, v->url, NULL, &opts) < 0)
    goto err;
  v->opened = av_gettime_relative() - t0;
  while (atomic_load(&phase) != 2) {
    if (av_read_frame(fmt, pkt) < 0)
      goto err;
    AVStream *st = fmt->streams[pkt->stream_index];
    AVCodecParameters *par = st->codecpar;
    int video = par->codec_type == AVMEDIA_TYPE_VIDEO;
    int sampling = atomic_load(&phase) == 1;
    if (sampling) {
      if (video)
        v->video++;
      if (par->codec_type == AVMEDIA_TYPE_AUDIO)
        v->audio++;
      v->bytes += pkt->size;
    }
    if (video && (!v->first || v->verify) &&
        (dec || pkt->flags & AV_PKT_FLAG_KEY)) {
      if (!dec) {
        v->key = av_gettime_relative() - t0;
        const AVCodec *codec = avcodec_find_decoder(par->codec_id);
        if (!codec)
          goto err;
        dec = avcodec_alloc_context3(codec);
        if (avcodec_parameters_to_context(dec, par) < 0)
          goto err;
        dec->thread_count = 1;
        dec->err_recognition = AV_EF_EXPLODE;
        if (avcodec_open2(dec, codec, NULL) < 0)
          goto err;
      }
      if (avcodec_send_packet(dec, pkt) < 0)
        goto err;
      for (;;) {
        int rc = avcodec_receive_frame(dec, frame);
        if (rc == AVERROR(EAGAIN))
          break;
        if (rc < 0 || frame->decode_error_flags ||
            (frame->flags & AV_FRAME_FLAG_CORRUPT))
          goto err;
        if (!v->first)
          v->first = av_gettime_relative() - t0;
        if (sampling)
          v->decoded++;
        av_frame_unref(frame);
      }
      if (v->first && !v->verify)
        avcodec_free_context(&dec);
    }
    av_packet_unref(pkt);
  }
  return NULL;
err:
  if (phase != 2)
    v->errors++;
  return NULL;
}
int main(void) {
  int n;
  if (scanf("%d", &n) != 1)
    return 1;
  Viewer *viewers = calloc(n, sizeof(Viewer));
  av_log_set_level(AV_LOG_ERROR);
  avformat_network_init();
  for (int i = 0; i < n; i++) {
    Viewer *v = &viewers[i];
    pthread_t thread;
    if (scanf("%255s%d%d", v->url, &v->delay, &v->verify) != 3)
      return 2;
    if (pthread_create(&thread, NULL, run, v))
      return 3;
  }
  puts("ready");
  fflush(stdout);
  int signal;
  if (scanf("%d", &signal) != 1)
    return 4;
  phase = 1;
  if (scanf("%d", &signal) != 1)
    return 5;
  if (signal == 3) {
    phase = 3;
    if (scanf("%d", &signal) != 1)
      return 6;
  }
  phase = 2;
  for (int i = 0; i < n; i++) {
    Viewer *v = &viewers[i];
    printf("%ld,%ld,%ld,%ld,%ld,%ld,%ld,%ld\n", v->opened, v->key, v->first,
           v->video, v->audio, v->bytes, v->decoded, v->errors);
  }
  fflush(stdout);
  _Exit(0);
}
