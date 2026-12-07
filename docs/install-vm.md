# Begom на Ubuntu 26.10 с тремя ВМ QEMU

Координатор, веб-шлюз, PostgreSQL, OpenBao и наблюдаемость работают на хосте под Docker Compose. Terraform создаёт \`worker-1`, `worker-2` и `worker-3` в отдельной сети libvirt. Ansible устанавливает агент на каждой ВМ как службу systemd. У всех трёх агентов один реальный источник Kinescope.

## 1. Подготовьте хост Ubuntu

Нужны Ubuntu 26.10 amd64, работающий KVM (вложенная виртуализация, если хост сам является ВМ), доступ в интернет, ориентировочно 12 ГиБ RAM и 60 ГиБ свободного диска. Выполняйте команды из корня репозитория по пути без пробелов.

Установите [Docker Engine и плагин Compose](https://docs.docker.com/engine/install/ubuntu/), [Terraform 1.6 или новее](https://developer.hashicorp.com/terraform/install) и Go 1.26.7 или новее. Для QEMU, libvirt и Ansible установите пакеты Ubuntu.

```bash
sudo apt update
sudo apt install qemu-system-x86 qemu-utils libvirt-daemon-system libvirt-clients \
  dnsmasq-base make ripgrep python3-venv openssh-client curl
sudo systemctl enable --now libvirtd.service
sudo usermod -aG libvirt,kvm,docker "$USER"
```

Перезайдите в сеанс, затем проверьте `docker compose version`, `docker info`, `virsh -c qemu:///system list` и `test -r /dev/kvm && test -w /dev/kvm`. Подсети `192.168.118.0/24` (ВМ) и `172.30.99.0/24` (Compose) должны быть свободны.

## 2. Создайте три ВМ через Terraform

```bash
mkdir -p .local-vm-ops
chmod 700 .local-vm-ops
ssh-keygen -t ed25519 -N '' -f "$PWD/.local-vm-ops/id_ed25519" -C begom-vm
export TF_VAR_ssh_public_key_path="$PWD/.local-vm-ops/id_ed25519.pub"
terraform -chdir=deploy/terraform init
terraform -chdir=deploy/terraform plan
terraform -chdir=deploy/terraform apply
terraform -chdir=deploy/terraform output -raw ansible_inventory > .local-vm-ops/inventory.yml
virsh -c qemu:///system net-dhcp-leases begom-workers
virsh -c qemu:///system list
```

Terraform использует [официальный cloud image Ubuntu 26.10](https://cloud-images.ubuntu.com/releases/stonking/release/). Если образ уже скачан и проверен по `SHA256SUMS`, передайте его абсолютный путь через `TF_VAR_ubuntu_image` перед `plan` и `apply`. Каждая ВМ получает 2 vCPU, 1536 МиБ RAM, разреженный диск 16 ГиБ и постоянный адрес `192.168.118.101–103`. В сеть с выходом через NAT ВМ входят по SSH как `ubuntu` с правами `sudo`; приватный ключ остаётся у оператора. На первом запуске каждой ВМ дождитесь DHCP и cloud-init.

## 3. Запустите координатор одной командой

```bash
bash deploy/vm.sh up
```

При первом запуске скрипт собирает бинарники для хоста и ВМ, создаёт `.local-vm-kinescope` с новым CA и паролем, затем выполняет `docker compose up`. Используется отдельный проект `begom-vm` со своими томами SQL и OpenBao. Веб-интерфейс доступен на **https://localhost:8447**, логин `admin`, пароль в `.local-vm-kinescope/client-password`. Для проверки TLS используйте CA из `.local-vm-kinescope/secrets/ca.crt`.

Если профиль уже инициализирован, из корня репозитория можно вызвать Compose напрямую.

```bash
docker compose --env-file deploy/vm.env --project-name begom-vm \
  -f docker-compose.yml -f deploy/compose.vm.yml up -d --build --wait --wait-timeout 240
bash deploy/vm.sh status
curl --cacert .local-vm-kinescope/secrets/ca.crt https://localhost:8447/readyz
```

До установки агентов три записи в разделе «Серверы» будут ждать heartbeat. Порты 8444 (mTLS API агентов) и 8200 (OpenBao) опубликованы на адресе моста `192.168.118.1`. Ключ для доступа к Kinescope не нужен. Агент обращается к публичному URL по числовому ID, проверяет условия скачивания и следует только разрешённым ссылкам. Общий предел Begom для реального источника составляет 1 запрос в секунду.

## 4. Установите агентов через Ansible

Подготовьте известные SSH host keys трёх свежих ВМ. При первом подключении по частной сети сохраните проверенные ключи в отдельный файл.

```bash
for octet in 101 102 103; do
  ssh -i "$PWD/.local-vm-ops/id_ed25519" \
    -o "UserKnownHostsFile=$PWD/.local-vm-ops/known_hosts" \
    "ubuntu@192.168.118.$octet" cloud-init status --wait
done
python3 -m venv .local-vm-ops/ansible
.local-vm-ops/ansible/bin/pip install -r deploy/ansible/requirements.txt
export ANSIBLE_CONFIG="$PWD/deploy/ansible/ansible.cfg"
.local-vm-ops/ansible/bin/ansible-playbook --syntax-check \
  -i .local-vm-ops/inventory.yml deploy/ansible/vm-workers.yml
sudo env ANSIBLE_CONFIG="$ANSIBLE_CONFIG" "$PWD/.local-vm-ops/ansible/bin/ansible-playbook" \
  -i "$PWD/.local-vm-ops/inventory.yml" --private-key "$PWD/.local-vm-ops/id_ed25519" \
  --ssh-common-args="-o UserKnownHostsFile=$PWD/.local-vm-ops/known_hosts" \
  deploy/ansible/vm-workers.yml
```

Локальный sudo нужен для чтения служебных ключей, которые сгенерировал Compose, и настройки NFS на хосте. Playbook экспортирует хранилище только трём IP и монтирует его в гостях на `/srv/begom`. ВМ разделяют файлы с координатором через NFSv4 с `sec=sys` и `root_squash`. Используйте этот вариант для доверенных ВМ на частном стенде. Профиль с Kerberos описан в [руководстве по Ubuntu 24.04](install-linux.md). При наличии хостового firewall разрешите гостям TCP 2049 до хоста.

В интерфейсе откройте «Серверы» и дождитесь статуса «В сети» и доступного хранилища у всех трёх агентов. Для диагностики на каждой гостевой машине используйте `sudo systemctl status begom-agent`, `sudo journalctl -u begom-agent -n 50` и `findmnt /srv/begom`. Для уже установленных узлов в интерфейсе доступны проверка SSH, управление службой и терминал.

## 5. Проверьте реальное видео

В веб-интерфейсе создайте и запустите «Парсинг» для диапазона с одним разрешённым Kinescope ID. Затем выберите результат в «Каталоге для скачивания», создайте задание скачивания и проверьте файл в «Видеогалерее». Для автоматической приёмки запустите штатный сценарий с актуальным числовым ID видео, скачивание которого разрешено владельцем.

```bash
python3 tests/kinescope/run.py --config .local-vm-kinescope/client.json \
  --id 203613411 --output artifacts/vm/kinescope
```

ID `203613411` использовался в [прогоне 6 ноября 2026 года](reports/2026-11-06-v2/kinescope.json). Если разрешение изменилось, подставьте актуальный разрешённый ID. Сценарий проверяет heartbeat трёх агентов, парсинг, публикацию, SHA-256, HTTP Range и превью. Для отдельной проверки выполнения работы каждым агентом создайте задание парсинга с одним выбранным узлом и повторите для остальных.

## Что делает «Добавить сервер»

В текущей ветке форма сохраняет IP/имя, SSH-порт, логин, параметры работы, закреплённый SSH host key и ссылку на секрет в OpenBao. Для heartbeat агенту дополнительно нужны сертификат mTLS для этого ID, OpenBao AppRole, конфигурация и доступное общее хранилище. Начальная инициализация этого стенда выпускает комплект для `worker-1`, `worker-2` и `worker-3`; playbook передаёт им комплект по SSH. Для нового ID за пределами этого набора автоматического выпуска идентичностей и установки из интерфейса в этой ветке нет.

Действие API `install` передаёт подписанный пакет на уже подготовленный узел через `begom-node-helper`. Вызов Ansible с логином и паролем или приватным ключом из формы ещё требуется реализовать для полного соответствия ТЗ.

## Остановка

`bash deploy/vm.sh down` останавливает Compose с сохранением томов. `virsh -c qemu:///system shutdown begom-worker-1` штатно выключает одну ВМ. Для удаления трёх гостевых дисков и сети этого стенда после остановки Compose просмотрите `terraform -chdir=deploy/terraform plan -destroy`, затем выполните `terraform -chdir=deploy/terraform destroy`. Установка NFS остаётся на хосте. При окончательном удалении стенда удалите его файл `/etc/exports.d/begom-vm.exports` и запись для `/srv/begom-vm-export` в `/etc/fstab`, примените `sudo exportfs -ra` и размонтируйте этот bind mount.
