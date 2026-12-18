# Homebrew formula for Riffle, served from this repository as a tap:
#
#   brew tap allank/riffle https://github.com/allank/riffle
#   brew trust --formula allank/riffle/riffle
#   brew install allank/riffle/riffle
#
# Builds from source against Homebrew's ONNX Runtime and embeds the
# BGE-small-en-v1.5 model, pinned by Hugging Face revision and checksum.
# See docs/adr/0007-onnx-runtime-embedder.md.
#
# On each release: tag it, then set url to the new tag's tarball and sha256
# to `curl -fsSL <url> | shasum -a 256`.
class Riffle < Formula
  desc "Offline semantic index of Markdown and Obsidian vaults for coding agents"
  homepage "https://github.com/allank/riffle"
  url "https://github.com/allank/riffle/archive/refs/tags/v3.0.0.tar.gz"
  sha256 "5bcff74f3a9bab1905124d916db79277494eabd5ddda135102e240876aa3b2c1"
  license "MIT"
  head "https://github.com/allank/riffle.git", branch: "main"

  depends_on "go" => :build
  depends_on "onnxruntime"

  # Hugging Face revision of BAAI/bge-small-en-v1.5 that both files come from.
  MODEL_REVISION = "5c38ec7c405ec4b44b94cc5a9bb96e735b38267a".freeze

  resource "model" do
    url "https://huggingface.co/BAAI/bge-small-en-v1.5/resolve/#{MODEL_REVISION}/onnx/model.onnx"
    sha256 "828e1496d7fabb79cfa4dcd84fa38625c0d3d21da474a00f08db0f559940cf35"
  end

  resource "tokenizer" do
    url "https://huggingface.co/BAAI/bge-small-en-v1.5/resolve/#{MODEL_REVISION}/tokenizer.json"
    sha256 "d241a60d5e8f04cc1b2b3e9ef7a4921b27bf526d9f6050ab90f9267a1f9e5c66"
  end

  def install
    model_dir = buildpath/"internal/embedder/model"
    resource("model").stage { model_dir.install "model.onnx" }
    resource("tokenizer").stage { model_dir.install "tokenizer.json" }

    ver = build.head? ? "HEAD-#{Utils.git_short_head}" : "v#{version}"
    ldflags = "-X github.com/allank/riffle/cmd.Version=#{ver}"
    system "go", "build", *std_go_args(ldflags:, output: libexec/"riffle"), "-tags", "embedmodel", "."

    # Point Riffle at Homebrew's ONNX Runtime whatever the prefix, unless the
    # user has set RIFFLE_ONNXRUNTIME_LIB themselves.
    ort = formula_opt_lib("onnxruntime")/shared_library("libonnxruntime")
    (bin/"riffle").write_env_script libexec/"riffle",
      RIFFLE_ONNXRUNTIME_LIB: "${RIFFLE_ONNXRUNTIME_LIB:-#{ort}}"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/riffle --version")

    # Indexing and querying exercise the embedded model and ONNX Runtime.
    vault = testpath/"vault"
    vault.mkpath
    (vault/"oauth.md").write "# OAuth\n\nRefresh tokens are rotated on every use and expire after thirty days."
    (vault/"garden.md").write "# Garden\n\nTomatoes need full sun, rich soil and steady watering."
    system bin/"riffle", "index", vault, "--full"
    cd vault do
      assert_match "oauth.md", shell_output("#{bin}/riffle query 'token rotation'")
    end
  end
end
