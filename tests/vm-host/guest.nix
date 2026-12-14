# A tiny offline initramfs for each boot path. The direct-boot kernel has
# virtio-mmio built in. The distro kernel needs PCI virtio modules.
{ pkgs }:
let
  micro = pkgs.fetchurl {
    url = "https://github.com/yeetrun/yeet-vm-images/releases/download/kernel-linux-7.3.8-yeet-v1/vmlinux";
    sha256 = "902cd5af1c3b28fa9d475bb6d62e746a3235c53f8ceaa50557d87f08ff20c621";
  };
  modules = pkgs.makeModulesClosure {
    kernel = pkgs.linux.modules;
    rootModules = [ "virtio_pci" "virtio_blk" "virtio_net" ];
    firmware = pkgs.emptyDirectory;
  };
in pkgs.runCommand "vm-probe-guest" {
  nativeBuildInputs = [ pkgs.cpio pkgs.xz pkgs.zstd pkgs.libisoburn pkgs.dosfstools pkgs.mtools ];
} ''
  mkdir -p $out root/{bin,dev,sys,proc}
  ln -s ${micro} $out/vmlinux
  ln -s ${pkgs.linux}/bzImage $out/bzImage
  cd root
  cp ${pkgs.pkgsStatic.busybox}/bin/busybox bin/
  ln -s busybox bin/sh
  install -m755 ${./init} init
  pack() {
    find . -print0 | sort -z | cpio --null --reproducible -o -H newc > "$out/$1"
  }
  pack micro.cpio
  while read -r module; do
    case "$module" in
      *.xz) xz -dc "$module" ;;
      *.zst) zstd -dc "$module" ;;
      *) cat "$module" ;;
    esac > "$(basename "$module" | cut -d. -f1).ko"
    echo "/bin/busybox insmod /$(basename "$module" | cut -d. -f1).ko" >> drivers
  done < ${modules}/insmod-list
  pack pci.cpio
  cd ..
  mkdir -p iso/isolinux
  cp -L "$out/bzImage" iso/vmlinuz
  cp "$out/pci.cpio" iso/initrd
  cp ${pkgs.syslinux}/share/syslinux/{isolinux.bin,ldlinux.c32} iso/isolinux/
  cat > iso/isolinux/isolinux.cfg <<'EOF'
  default test
  label test
    kernel /vmlinuz
    append initrd=/initrd console=ttyS0 quiet panic=1
  EOF
  cat > grub.cfg <<'EOF'
  search --file --set=root /vmlinuz
  linux /vmlinuz console=ttyS0 quiet panic=1
  initrd /initrd
  boot
  EOF
  ${pkgs.grub2_efi}/bin/grub-mkstandalone -O x86_64-efi -o BOOTX64.EFI "boot/grub/grub.cfg=grub.cfg"
  mkfs.vfat -C iso/efi.img 24576
  mmd -i iso/efi.img ::/EFI ::/EFI/BOOT
  mcopy -i iso/efi.img BOOTX64.EFI ::/EFI/BOOT/
  mkdir seed
  echo "instance-id: dual-test" > seed/meta-data
  xorriso -as mkisofs -V cidata -o "$out/seed.iso" seed
  xorriso -as mkisofs -o "$out/installer.iso" -b isolinux/isolinux.bin     -c isolinux/boot.cat -no-emul-boot -boot-load-size 4 -boot-info-table     -eltorito-alt-boot -e efi.img -no-emul-boot iso
''
