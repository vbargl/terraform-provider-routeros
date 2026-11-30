# Download the pinned RouterOS command tree dumps and rebuild the compact schema.
# The dumps are /console/inspect output published by tikoci/restraml
# (Unlicense). Run from the repository root:
#   nu --no-config-file schema/fetch.nu
# Then run `go generate ./internal/provider`.

const version = "7.25.2"
const dumps = [
  # arm64 and x86 CHR with all extra packages. arm64 adds ZeroTier.
  {name: "deep-inspect.arm64.json", sha256: "92339a225ddec2ae43545b49c01a7ed6458dda8d79f106a4345322460d6327af"}
  {name: "deep-inspect.x86.json", sha256: "38c81bf39ff424bf6aa9a5e9b91c47f5081012e9602d8a7ce56c325d7f3a7125"}
]

def main [] {
  let cache = $"schema/.cache/($version)"
  mkdir $cache
  let files = $dumps | each {|dump|
    let url = $"https://tikoci.github.io/restraml/($version)/extra/($dump.name)"
    let file = $"($cache)/($dump.name)"
    if not ($file | path exists) {
      http get --raw $url | save --raw $file
    }
    let actual = open --raw $file | hash sha256
    if $actual != $dump.sha256 {
      rm $file
      error make {msg: $"checksum mismatch for ($url): ($actual)"}
    }
    {file: $file, source: $"($url) sha256:($dump.sha256)"}
  }
  let sources = $files | each {|f| ["-source" $f.source] } | flatten
  ^go run ./internal/generator extract -version $version -out $"schema/routeros-($version).json" ...$sources ...($files | get file)
}
