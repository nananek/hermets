# Alpine Cloud Init 用 seed

`user-data.example.yaml` と `meta-data.example.yaml` を Alpine Cloud Init イメージの
NoCloud seed として渡します。`user-data.example.yaml` の SSH 公開鍵は差し替えてください。

```sh
cp user-data.example.yaml user-data.yaml
cp meta-data.example.yaml meta-data.yaml
# user-data.yaml の ssh-ed25519 ... を maintainer の公開鍵に差し替える
cloud-localds seed.iso user-data.yaml meta-data.yaml
```

QEMU 例:

```sh
qemu-system-x86_64 \
  -drive file=alpine-cloud-init.qcow2,if=virtio \
  -drive file=seed.iso,format=raw,if=virtio \
  -netdev user,id=n0,hostfwd=tcp::2222-:22 -device virtio-net-pci,netdev=n0 \
  -nographic
```

初回起動後に `maintainer` で SSH 接続し、`ansible-playbook site.yml` を実行します。
`maintainer` はパスワードなしで sudo できますが、ログインは SSH 公開鍵のみです。
