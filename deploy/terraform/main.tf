terraform {
  required_version = ">= 1.6"
  required_providers {
    libvirt = {
      source  = "dmacvicar/libvirt"
      version = "0.9.9"
    }
  }
}

provider "libvirt" {
  uri = "qemu:///system"
}

variable "ssh_public_key_path" {
  description = "Path to an OpenSSH public key for the Ubuntu provisioning user"
  type        = string
}

variable "ubuntu_image" {
  description = "Ubuntu amd64 cloud image URL or absolute path to a verified QCOW2 file"
  type        = string
  default     = "https://cloud-images.ubuntu.com/releases/stonking/release/ubuntu-26.10-server-cloudimg-amd64.img"
}

locals {
  gateway = "192.168.118.1"
  workers = {
    for index in range(1, 4) : "worker-${index}" => {
      ip  = "192.168.118.${100 + index}"
      mac = format("52:54:00:be:60:%02x", index)
      uid = 10000 + index
    }
  }
}

resource "libvirt_network" "workers" {
  name      = "begom-workers"
  autostart = true
  bridge    = { name = "virbr-begom" }
  forward   = { mode = "nat" }
  ips = [{
    address = local.gateway
    prefix  = 24
    dhcp = {
      ranges = [{ start = "192.168.118.150", end = "192.168.118.199" }]
      hosts = [
        for name, worker in local.workers : { name = name, mac = worker.mac, ip = worker.ip }
      ]
    }
  }]
}

resource "libvirt_pool" "workers" {
  name   = "begom-workers"
  type   = "dir"
  target = { path = "/var/lib/libvirt/images/begom-workers", permissions = { mode = "0755" } }
}

resource "libvirt_volume" "ubuntu" {
  name = "ubuntu-base.qcow2"
  pool = libvirt_pool.workers.name
  # This is the unmodified public image shared read-only by three QEMU users.
  target = { format = { type = "qcow2" }, permissions = { mode = "0644" } }
  create = { content = { url = var.ubuntu_image } }
}

resource "libvirt_volume" "root" {
  for_each = local.workers

  name          = "begom-${each.key}.qcow2"
  pool          = libvirt_pool.workers.name
  capacity      = 16
  capacity_unit = "GiB"
  target        = { format = { type = "qcow2" } }
  backing_store = {
    path   = libvirt_volume.ubuntu.path
    format = { type = "qcow2" }
  }
}

resource "libvirt_cloudinit_disk" "worker" {
  for_each = local.workers

  name      = "begom-${each.key}"
  meta_data = yamlencode({ instance-id = "begom-${each.key}", local-hostname = each.key })
  user_data = "#cloud-config\n${yamlencode({
    ssh_pwauth   = false
    disable_root = true
    users = [{
      name                = "ubuntu"
      shell               = "/bin/bash"
      lock_passwd         = true
      sudo                = "ALL=(ALL) NOPASSWD:ALL"
      ssh_authorized_keys = [trimspace(file(pathexpand(var.ssh_public_key_path)))]
    }]
  })}"
}

resource "libvirt_volume" "seed" {
  for_each = local.workers

  name   = "begom-${each.key}-seed.iso"
  pool   = libvirt_pool.workers.name
  create = { content = { url = libvirt_cloudinit_disk.worker[each.key].path } }
}

resource "libvirt_domain" "worker" {
  for_each = local.workers

  name        = "begom-${each.key}"
  type        = "kvm"
  running     = true
  autostart   = true
  memory      = 1536
  memory_unit = "MiB"
  vcpu        = 2
  os          = { type = "hvm", type_arch = "x86_64", type_machine = "q35" }
  cpu         = { mode = "host-model" }
  features    = { acpi = true, apic = {} }
  devices = {
    disks = [
      {
        source = { volume = { pool = libvirt_volume.root[each.key].pool, volume = libvirt_volume.root[each.key].name } }
        driver = { type = "qcow2" }
        target = { dev = "vda", bus = "virtio" }
      },
      {
        device = "cdrom"
        source = { volume = { pool = libvirt_volume.seed[each.key].pool, volume = libvirt_volume.seed[each.key].name } }
        target = { dev = "sda", bus = "sata" }
      }
    ]
    interfaces = [{
      type   = "network"
      source = { network = { network = libvirt_network.workers.name } }
      model  = { type = "virtio" }
      mac    = { address = each.value.mac }
    }]
    consoles = [{ target = { type = "serial", port = 0 } }]
  }
}

output "worker_ips" {
  value = { for name, worker in local.workers : name => worker.ip }
}

output "ansible_inventory" {
  value = yamlencode({
    all = {
      vars = { begom_vm_gateway = local.gateway }
      children = {
        agents = {
          vars = { ansible_user = "ubuntu" }
          hosts = {
            for name, worker in local.workers : name => {
              ansible_host = worker.ip
              begom_uid    = worker.uid
            }
          }
        }
      }
    }
  })
}
