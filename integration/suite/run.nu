#!/usr/bin/env nu
# Acceptance suite on a disposable CHR. See integration/suite/README.md.

const version = "7.25.2"
const images = {
  chr: {file: "chr-7.25.2.img.zip", sha256: "b0df0acb3f2070fb94d9e30bd8a8566bb622034786bb4f759f837cf2aa05bacb"}
  packages: {file: "all_packages-x86-7.25.2.zip", sha256: "da46a7ad6bbe2a8031cef55f7be8a6a2eccb7b1895e349b31e8e9ad0a0ae8a84"}
}
const suite = path self .
const repo = path self ../..

def require [condition: bool, message: string] {
  if not $condition { error make {msg: $message} }
}

def --wrapped tf [...args: string] {
  let result = ^($env.TERRAFORM_BIN? | default terraform) ...$args -no-color | complete
  if $result.exit_code != 0 {
    print $result.stdout $result.stderr
    error make {msg: $"terraform ($args | first) failed"}
  }
  $result.stdout
}

def --wrapped tf-exit [...args: string] {
  ^($env.TERRAFORM_BIN? | default terraform) ...$args -no-color | complete
}

def fetch [name: string, cache: string] {
  let image = $images | get $name
  let file = $cache | path join $image.file
  if not ($file | path exists) {
    http get --raw $"https://download.mikrotik.com/routeros/($version)/($image.file)" | save --raw $file
  }
  let actual = open --raw $file | hash sha256
  if $actual != $image.sha256 {
    rm $file
    error make {msg: $"checksum mismatch for ($image.file): ($actual)"}
  }
  $file
}

def start-chr [work: string, ports: record] {
  (^qemu-system-x86_64 -enable-kvm -m 1024 -smp 2
    -drive $"file=($work)/disk.img,format=raw,if=virtio"
    -nic $"user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:($ports.api)-:8728,hostfwd=tcp:127.0.0.1:($ports.ssl)-:8729,hostfwd=udp:127.0.0.1:($ports.dns)-:53"
    -display none -serial $"file:($work)/serial.log" -pidfile $"($work)/qemu.pid" -daemonize)
}

def stop-chr [work: string] {
  let pidfile = $work | path join qemu.pid
  if ($pidfile | path exists) {
    let pid = open $pidfile | str trim | into int
    try { kill $pid }
    # Wait until QEMU has released the disk.
    for _ in 1..50 {
      if (ps | where pid == $pid | is-empty) { break }
      sleep 200ms
    }
    rm -f $pidfile
  }
}

def lab [work: string, ports: record, command: string, ...args: string] {
  ^$"($work)/bin/lab" $command -api $"127.0.0.1:($ports.api)" -dir $"($work)/lab" ...$args
}

# Copies a fixture to its own directory with the shared provider configuration.
def prepare [work: string, name: string] {
  let dir = $work | path join fixtures $name
  mkdir $dir
  cp ...(glob ($suite | path join fixtures $name "*.tf")) $dir
  cp ($suite | path join provider.tf) $dir
  $dir
}

# Fails unless the plan has no changes.
def clean-plan [step: string, context: string] {
  let result = tf-exit plan -detailed-exitcode -var $"step=($step)"
  if $result.exit_code != 0 {
    print $result.stdout $result.stderr
    error make {msg: $"($context): expected no changes"}
  }
}

# Attributes that differ between the prior state and the plan.
def planned-changes [plan: string] {
  tf show -json $plan | from json | get -o resource_changes | default [] | where {|change| $change.change.actions != [no-op] and $change.change.actions != [read] } | each {|change|
    let before = $change.change.before | default {}
    let after = $change.change.after | default {}
    let unknown = $change.change.after_unknown | default {}
    let keys = ($before | columns) ++ ($after | columns) | uniq
    let changed = $keys | where {|key| ($before | get -o $key) != ($after | get -o $key) or ($unknown | get -o $key | default false) == true }
    {address: $change.address, changed: $changed}
  }
}

def check-clean [contents: string, secrets: list<string>] {
  for value in $secrets {
    require (not ($contents | str contains $value)) 'A credential appeared in a Terraform artifact'
  }
  for field in [private-key private_key preshared-key preshared_key] {
    require (not ($contents | str contains $"\"($field)\"")) 'A key field appeared in a Terraform artifact'
  }
}

# Runs create, re-plan, update, drift, import and destroy for one fixture.
def check-fixture [work: string, name: string, secrets: list<string>, ports: record] {
  let options = $suite | path join fixtures $name suite.nuon | if ($in | path exists) { open $in } else { {} }
  let allowed = $options | get -o import_changes | default []
  let dns_ordering = $name in ["dns-ordering" "dns-ordering-optin" "dns-ordering-create"]
  let dir = prepare $work $name
  cd $dir
  print $"== ($name)"

  tf apply -auto-approve -var step=create | ignore
  clean-plan create $"($name) after create"
  if $name == "dns-ordering-create" { lab $work $ports dns-check $"127.0.0.1:($ports.dns)" "192.0.2.2" } else if $name in ["dns-ordering" "dns-ordering-optin"] { lab $work $ports dns-check $"127.0.0.1:($ports.dns)" "192.0.2.1" }
  tf apply -auto-approve -var step=update | ignore
  clean-plan update $"($name) after update"
  if $dns_ordering { lab $work $ports dns-check $"127.0.0.1:($ports.dns)" "192.0.2.2" }
  print "   create, update: ok"

  if not ($options | get -o skip_drift | default false) {
    # Simulate an external writer; ordinary value drift uses a second state copy.
    if $dns_ordering {
      # An external writer forces an actual move; changing to an anchor
      # already later in the list would not constitute order drift.
      lab $work $ports dns-drift
    } else {
      cp terraform.tfstate external.tfstate
      tf apply -auto-approve -state=external.tfstate -var step=drift | ignore
    }
    if $dns_ordering { lab $work $ports dns-check $"127.0.0.1:($ports.dns)" "192.0.2.1" }
    let drift = tf-exit plan -detailed-exitcode -var step=update
    require ($drift.exit_code == 2) $"($name): expected Terraform to detect out-of-band changes"
    tf apply -auto-approve -var step=update | ignore
    clean-plan update $"($name) after reconciling drift"
    if $dns_ordering { lab $work $ports dns-check $"127.0.0.1:($ports.dns)" "192.0.2.2" }
    rm -f external.tfstate external.tfstate.backup
    print "   drift: ok"
  }

  let resources = tf show -json | from json | get -o values.root_module.resources | default [] | where mode == managed and ($it.type | str starts-with routeros_)
  for resource in $resources {
    tf state rm $resource.address | ignore
    tf import -var step=update $resource.address $resource.values.id | ignore
  }
  tf plan -out=import.plan -var step=update | ignore
  for change in (planned-changes import.plan) {
    let unexpected = $change.changed | where {|key| $key not-in $allowed }
    require ($unexpected | is-empty) $"($name): import of ($change.address) planned changes to ($unexpected | to nuon)"
  }
  tf apply -auto-approve import.plan | ignore
  clean-plan update $"($name) after import"
  print $"   import of ($resources | length) resources: ok"

  # Write-only values of the fixture must not reach state either.
  let fixture_secrets = $options | get -o secrets | default []
  check-clean (open --raw terraform.tfstate) ($secrets ++ $fixture_secrets)
  tf destroy -auto-approve -var step=update | ignore
  require ((tf state list | str trim) == "") $"($name): resources left in state after destroy"
  print "   destroy: ok"
}

# Run the suite. Without fixture names, every fixture runs.
def main [
  ...fixtures: string    # fixture directory names under integration/suite/fixtures
  --api: int = 18728     # host port for the plain API, used only to bootstrap
  --ssl: int = 18729     # host port for API-SSL
  --keep                 # leave the CHR running and the work directory in place
] {
  let all = ls ($suite | path join fixtures) | where type == dir | get name | path basename | sort
  let selected = if ($fixtures | is-empty) { $all } else { $fixtures }
  for name in $selected { require ($name in $all) $"unknown fixture ($name)" }
  let needs = $selected | each {|name| $suite | path join fixtures $name suite.nuon | if ($in | path exists) { open $in | get -o packages | default [] } else { [] } } | flatten | uniq

  let cache = $suite | path join .cache
  mkdir $cache
  let work = ^mktemp -d | str trim
  let ports = {api: $api, ssl: $ssl, dns: ($ssl + 1)}
  try {
    mkdir ($work | path join bin) ($work | path join lab) ($work | path join fixtures)
    ^chmod 700 ($work | path join lab)
    do {
      cd $repo
      with-env {CGO_ENABLED: "0"} {
        ^go build -o ($work | path join bin terraform-provider-routeros) ./cmd/terraform-provider-routeros
        ^go build -o ($work | path join bin lab) ./integration/suite/lab
      }
    }
    ^unzip -q -o (fetch chr $cache) -d $work
    mv ($work | path join $"chr-($version).img") ($work | path join disk.img)
    # Room for container images.
    ^truncate -s 1G ($work | path join disk.img)

    start-chr $work $ports
    lab $work $ports bootstrap
    if ($needs | is-not-empty) {
      ^unzip -q -o (fetch packages $cache) ...($needs | each {|p| $"($p)-($version).npk" }) -d ($work | path join packages)
      lab $work $ports install ...(glob ($work | path join packages "*.npk"))
      sleep 20sec
      if "container" in $needs {
        lab $work $ports device-mode container
        # A cold restart confirms the device-mode change.
        stop-chr $work
        start-chr $work $ports
      }
      lab $work $ports wait
    }

    let secrets = [admin tf tfkey tfpolicy] | each {|name| open --raw ($work | path join lab $name) | str trim }
    $"provider_installation {\n  dev_overrides { \"vbargl/routeros\" = \"($work)/bin\" }\n  direct {}\n}\n" | save ($work | path join tfrc)
    with-env {
      TF_CLI_CONFIG_FILE: ($work | path join tfrc)
      TF_IN_AUTOMATION: "1"
      TF_VAR_address: $"localhost:($ssl)"
      TF_VAR_ca_cert_file: ($work | path join lab ca.pem)
      ROUTEROS_USERNAME: tf
      ROUTEROS_PASSWORD: ($secrets | get 1)
      ROUTEROS_EPHEMERAL_USERNAME: tfkey
      ROUTEROS_EPHEMERAL_PASSWORD: ($secrets | get 2)
      TF_VAR_policy_username: tfpolicy
      TF_VAR_policy_password: ($secrets | get 3)
    } {
      hide-env -i TF_LOG TF_LOG_CORE TF_LOG_PROVIDER TF_LOG_PATH
      for name in $selected { check-fixture $work $name $secrets $ports }
    }
  } catch {|failure|
    if not $keep {
      stop-chr $work
      rm -rf $work
    }
    error make {msg: $failure.msg}
  }
  if $keep {
    print $"CHR kept running. Work directory: ($work)"
  } else {
    stop-chr $work
    rm -rf $work
  }
  print $"Passed: ($selected | str join ', ')"
}
