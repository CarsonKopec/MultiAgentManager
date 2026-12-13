#!/usr/bin/perl
# crew-pct-exec: lets crew run commands in its own containers.
#
# `crew proxmox setup` installs this on a Proxmox VE node and adds crew's SSH
# key to root's authorized_keys with command="/usr/local/sbin/crew-pct-exec"
# and restrict: that key runs this script and nothing else, without a
# terminal or forwarding. The request arrives in SSH_ORIGINAL_COMMAND:
#
#   ping                          prints "crew-pct-exec <version> <node> <pool>"
#   exec <vmid> <seconds> <cmd>   runs <cmd> with /bin/sh -c inside the container,
#                                 for at most <seconds>, and exits with its status
#
# Only unprivileged containers in the pool below qualify, on any node of the
# cluster: another node's container is reached over the cluster's own SSH.
# A refusal exits 125 with the reason on stderr. Nothing from the request
# reaches a shell on the node; the command runs only inside the container.
use strict;
use warnings;
use File::Glob qw(bsd_glob);
use JSON::PP ();
use POSIX ();

my $VERSION = 1;
my $POOL    = '__POOL__';

# Where Proxmox keeps things; the tests point these at fakes.
my $PVE     = '/etc/pve';
my $PVESH   = '/usr/bin/pvesh';
my $PCT     = '/usr/sbin/pct';
my $TIMEOUT = '/usr/bin/timeout';

$ENV{PATH} = '/usr/sbin:/usr/bin:/sbin:/bin';

sub refuse {
    print STDERR "crew-pct-exec: $_[0]\n";
    exit 125;
}

sub quote {
    my ($s) = @_;
    $s =~ s/'/'\\''/g;
    return "'$s'";
}

# This node's name as Proxmox uses it: the host name without its domain.
my $here = (POSIX::uname())[1];
$here =~ s/\..*//s;

my $req = $ENV{SSH_ORIGINAL_COMMAND} // '';
if ($req eq 'ping') {
    print "crew-pct-exec $VERSION $here $POOL\n";
    exit 0;
}

my ($vmid, $secs, $cmd) = $req =~ /\Aexec (\d{1,9}) (\d{1,5}) (.+)\z/s
    or refuse('this key only runs commands in crew\'s containers: exec <vmid> <seconds> <command>');
($secs >= 1 && $secs <= 7200) or refuse("a command may run for 1 to 7200 seconds, not $secs");

# The container's configuration; /etc/pve holds every node's.
my @confs = bsd_glob("$PVE/nodes/*/lxc/$vmid.conf");
@confs == 1 or refuse("CT $vmid does not exist on this cluster");
my ($node) = $confs[0] =~ m{/nodes/([A-Za-z0-9][A-Za-z0-9._-]*)/lxc/\d+\.conf\z}
    or refuse("CT $vmid is on a node whose name crew does not expect");

open(my $fh, '<', $confs[0]) or refuse("cannot read the configuration of CT $vmid: $!");
my $unprivileged = 0;
while (my $line = <$fh>) {
    last if $line =~ /^\[/;    # a snapshot's or the pending section
    $unprivileged = 1 if $line =~ /^unprivileged:\s*1\s*$/;
}
close($fh);
$unprivileged or refuse("CT $vmid is privileged; crew runs commands only in unprivileged containers");

open(my $ph, '-|', $PVESH, 'get', '/cluster/resources', '--type', 'vm', '--output-format', 'json')
    or refuse("cannot run pvesh: $!");
my $json = do { local $/; <$ph> };
close($ph);
my $guests = eval { JSON::PP::decode_json($json // '') };
ref($guests) eq 'ARRAY' or refuse('cannot list the cluster\'s guests (pvesh get /cluster/resources)');
my ($guest) = grep { ($_->{type} // '') eq 'lxc' && ($_->{vmid} // '') eq $vmid } @$guests;
($guest && ($guest->{pool} // '') eq $POOL)
    or refuse("CT $vmid is not in the $POOL pool; crew runs commands only in its own containers");

my @run = ($TIMEOUT, '--kill-after=10', $secs, $PCT, 'exec', $vmid, '--', '/bin/sh', '-c', $cmd);
if ($node eq $here) {
    exec { $run[0] } @run or refuse("cannot run pct: $!");
}

# Another node's container: through the cluster's SSH, as Proxmox itself
# reaches other nodes. The remote shell sees only quoted words.
my @ssh = eval {
    require PVE::SSHInfo;
    my $info = PVE::SSHInfo::get_ssh_info($node);
    @{ PVE::SSHInfo::ssh_info_to_command($info) };
};
@ssh or refuse("cannot reach node $node over the cluster's SSH: " . ($@ || 'no address'));
exec { $ssh[0] } @ssh, join(' ', map { quote($_) } @run) or refuse("cannot run ssh: $!");
