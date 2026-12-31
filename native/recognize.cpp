// Narrow adapter to transcribe.cpp's public C API. The stock CLI's JSON
// contains segments, while Cleanr needs the individual word boundaries.
#include <transcribe.h>
#include <cstdio>
#include <iostream>
#include <memory>
#include <string>
#include <vector>

// Always return through main so the session releases its Metal resources
// before ggml tears down the device. Code 3 asks Cleanr for shorter input.
static int report(transcribe_status status) {
    std::cerr << "transcribe.cpp: " << transcribe_status_string(status) << '\n';
    if (status == TRANSCRIBE_ERR_OUTPUT_TRUNCATED ||
        status == TRANSCRIBE_ERR_OUTPUT_REPETITION) return 3;
    return 1;
}

int main(int argc, char **argv) {
    const bool cpu = argc == 3 && std::string(argv[2]) == "--cpu";
    if (argc != 2 && !cpu) return 2;
    std::vector<float> pcm;
    float block[16384];
    while (size_t n = std::fread(block, sizeof(float), 16384, stdin)) {
        pcm.insert(pcm.end(), block, block + n);
    }
    if (std::ferror(stdin) || pcm.empty()) return 1;

    struct transcribe_session *session = nullptr;
    struct transcribe_model_load_params load;
    transcribe_model_load_params_init(&load);
    if (cpu) load.backend = TRANSCRIBE_BACKEND_CPU;
    auto status = transcribe_open(argv[1], &load, nullptr, &session);
    if (status != TRANSCRIBE_OK) return report(status);
    std::unique_ptr<struct transcribe_session, decltype(&transcribe_session_free)>
        owner(session, transcribe_session_free);
    struct transcribe_run_params params;
    transcribe_run_params_init(&params);
    params.language = "en";
    params.timestamps = TRANSCRIBE_TIMESTAMPS_WORD;
    status = transcribe_run(session, pcm.data(), static_cast<int>(pcm.size()), &params);
    if (status != TRANSCRIBE_OK) return report(status);

    // Long-form recognition can lose alignment for just one piece while
    // returning valid timed words for all the others.
    for (int i = 0; i < transcribe_n_segments(session); ++i) {
        struct transcribe_segment segment;
        transcribe_segment_init(&segment);
        status = transcribe_get_segment(session, i, &segment);
        if (status != TRANSCRIBE_OK) return report(status);
        if (segment.n_words == 0 && segment.text && *segment.text) return 3;
    }
    int count = transcribe_n_words(session);
    if (count == 0 && *transcribe_full_text(session)) return 3;
    for (int i = 0; i < count; ++i) {
        struct transcribe_word word;
        transcribe_word_init(&word);
        status = transcribe_get_word(session, i, &word);
        if (status != TRANSCRIBE_OK) return report(status);
        if (!word.text) return 1;
        std::string text(word.text);
        for (char &c : text) {
            if (c == '\n' || c == '\r' || c == '\t') c = ' ';
        }
        std::cout << word.t0_ms << '\t' << word.t1_ms << '\t' << text << '\n';
    }
    return std::cout.flush() ? 0 : 1;
}
