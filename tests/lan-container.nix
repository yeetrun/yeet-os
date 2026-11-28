# A container sits behind NAT inside a Yeet service namespace. The LAN peer
# supplies DHCP and DNS and connects back to the container's published port.
{ pkgs }:
let
  probe = pkgs.dockerTools.buildLayeredImage {
    name = "lan-probe";
    tag = "test";
    contents = [ pkgs.busybox ];
  };
  serviceNS = ../yeet/pkg/netns/netns-scripts/service-ns;
in pkgs.testers.runNixOSTest {
  name = "yeet-lan-container";
  nodes.peer = { ... }: {
    networking.interfaces.eth1.ipv4.addresses = [{ address = "192.0.2.1"; prefixLength = 24; }];
    networking.firewall.interfaces.eth1.allowedUDPPorts = [ 53 67 ];
    services.dnsmasq = {
      enable = true;
      settings = {
        interface = "eth1";
        bind-interfaces = true;
        no-resolv = true;
        address = "/probe.test/203.0.113.57";
        dhcp-range = "192.0.2.10,192.0.2.20,255.255.255.0,1h";
        dhcp-host = "02:00:00:00:00:10,192.0.2.10";
      };
    };
  };
  nodes.appliance = { ... }: {
    virtualisation.interfaces.eth1 = { vlan = 1; assignIP = false; };
    virtualisation.memorySize = 1536;
    virtualisation.docker.enable = true;
    systemd.services.docker.path = [ pkgs.nftables ];
    virtualisation.docker.daemon.settings.firewall-backend = "nftables";
    networking.bridges.lanbr.interfaces = [ "eth1" ];
    networking.interfaces.lanbr.ipv4.addresses = [{ address = "192.0.2.2"; prefixLength = 24; }];
    networking.interfaces.eth1.useDHCP = false;
    boot.kernelModules = [ "br_netfilter" ];
    boot.kernel.sysctl."net.bridge.bridge-nf-call-iptables" = 1;
    environment.systemPackages = [ pkgs.dhcpcd pkgs.iproute2 pkgs.iptables ];
  };
  testScript = ''
    start_all()
    peer.wait_for_unit("dnsmasq.service")
    appliance.wait_for_unit("dhcpcd.service")
    appliance.wait_for_unit("docker.service")
    appliance.succeed("docker load -i ${probe}")
    ns = "yeet-lanprobe-ns"
    appliance.succeed("SERVICE_NAME=lanprobe MACVLAN_PARENT=lanbr MACVLAN_MAC=02:00:00:00:00:10 MACVLAN_INTERFACE=ymv-probe bash ${serviceNS} setup")
    appliance.wait_until_succeeds(f"ip -n {ns} -4 addr show dev ymv-probe | grep -F '192.0.2.10/'")
    appliance.succeed("docker run -d --name probe --network none lan-probe:test /bin/sh -ec 'mkdir /www; echo reached >/www/index.html; exec /bin/httpd -f -p 8080 -h /www'")
    # Wire the container's endpoint as the Yeet Docker network driver does.
    pid = appliance.succeed("docker inspect -f '{{.State.Pid}}' probe").strip()
    appliance.succeed(
      f"ip -n {ns} link add inner type veth peer name eth0 netns {pid}",
      f"ip -n {ns} addr add 198.51.100.1/24 dev inner",
      f"ip -n {ns} link set inner up",
      f"nsenter -t {pid} -n ip addr add 198.51.100.2/24 dev eth0",
      f"nsenter -t {pid} -n ip link set eth0 up",
      f"nsenter -t {pid} -n ip route add default via 198.51.100.1",
      f"ip netns exec {ns} sysctl -w net.ipv4.ip_forward=1",
      f"ip netns exec {ns} iptables -t nat -A POSTROUTING -o ymv-probe -j MASQUERADE",
      f"ip netns exec {ns} iptables -t nat -A PREROUTING -i ymv-probe -p tcp --dport 18080 -j DNAT --to-destination 198.51.100.2:8080",
    )
    appliance.succeed("docker exec probe nslookup -type=A probe.test 192.0.2.1 | grep -F '203.0.113.57'")
    assert peer.succeed("curl -fsS --max-time 5 http://192.0.2.10:18080/").strip() == "reached"
    # A simple LAN can pass packets even with a macvlan stacked on the
    # bridge. Guard the namespace boundary as well as its observable behavior.
    import json
    link = json.loads(appliance.succeed(f"ip -j -d -n {ns} link show dev ymv-probe"))[0]
    assert link["linkinfo"]["info_kind"] == "veth", link
  '';
}
