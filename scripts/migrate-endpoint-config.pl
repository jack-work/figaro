#!/usr/bin/env perl
use strict;
use warnings;

my $dry = 0;
my $back = 0;
my @files;
for (@ARGV) {
    if ($_ eq '-n') { $dry = 1; next }
    if ($_ eq '-r') { $back = 1; next }
    if ($_ eq '-h' || $_ eq '--help') {
        print "usage: migrate-endpoint-config.pl [-n] [-r] [config.toml ...]\n";
        print "Renames the retired endpoint keys of figaro 0.104 in each file (default: \$FIGARO_CONFIG_DIR or ~/.config/figaro, config.toml). -n prints the counts and writes nothing. -r renames them back, for a rollback to 0.103.\n";
        exit 0;
    }
    push @files, $_;
}
if (!@files) {
    my $dir = $ENV{FIGARO_CONFIG_DIR} || "$ENV{HOME}/.config/figaro";
    @files = ("$dir/config.toml");
}

my ($old, $new) = ('door', 'endpoint');
($old, $new) = ($new, $old) if $back;
my $failed = 0;
for my $f (@files) {
    my $fh;
    if (!open $fh, '<', $f) {
        print STDERR "$f: $!\n";
        $failed = 1;
        next;
    }
    my @lines = <$fh>;
    close $fh;
    my %n;
    my $table = '';
    for (@lines) {
        if (/^\s*\[\[?\s*([^\]]+?)\s*\]\]?/) {
            $table = $1;
            $n{"[$old...] tables"} += s/^(\s*\[\[?\s*)$old(\s*[\].])/$1$new$2/;
            next;
        }
        next if /^\s*#/;
        if ($table eq '') {
            $n{"top-level $old keys"} += s/^(\s*)$old(\s*[.=])/$1$new$2/;
            $n{"dotted box keys"} += s/^(\s*sandbox\.boxes\.[^.=\s]+\.)(host_)?$old(\s*=)/$1.($2 \/\/ '').$new.$3/e;
        } elsif ($table =~ /^sandbox\.boxes\.[^.]+$/) {
            $n{"box keys"} += s/^(\s*)(host_)?$old(\s*=)/$1.($2 \/\/ '').$new.$3/e;
        } elsif ($table eq 'sandbox') {
            $n{"dotted box keys"} += s/^(\s*boxes\.[^.=\s]+\.)(host_)?$old(\s*=)/$1.($2 \/\/ '').$new.$3/e;
        }
    }
    my $total = 0;
    $total += $_ for values %n;
    for my $k (sort keys %n) {
        printf "%s: %d %s\n", $f, $n{$k}, $k if $n{$k};
    }
    printf "%s: %d rewrites%s\n", $f, $total, $dry ? ' (dry run, nothing written)' : '';
    my @left = grep { !/^\s*#/ && /^\s*(\[\s*)?(\w+\.)*(host_)?$old\b/ } @lines;
    if (@left) {
        print STDERR "$f: still names the retired word; edit by hand:\n", @left;
        $failed = 1;
    }
    next if $dry || !$total;
    my $tmp = "$f.endpoint-migrate.$$";
    open my $out, '>', $tmp or die "$tmp: $!\n";
    print $out @lines;
    close $out or die "$tmp: $!\n";
    my $mode = (stat $f)[2] & 07777;
    chmod $mode, $tmp;
    rename $tmp, $f or die "rename $tmp: $!\n";
}

exit $failed if $back;

my $cache = ($ENV{FIGARO_CACHE_DIR} || ($ENV{XDG_CACHE_HOME} || "$ENV{HOME}/.cache") . '/figaro') . "/troupe-${old}s.json";
print <<"EOT";

Checklist for figaro 0.104 (protocol 2), at the pin bump:
  1. Every node in the troupe moves in one window: protocol 1 and 2 refuse each other.
  2. A node whose config.toml Nix renders (services.figaro.settings) renames settings.$old.* to settings.endpoint.* in the pin-bump commit; this script cannot reach it.
  3. House mode (services.figaro users): the socket group is now figaro-endpoint, with a new gid. Each user in it needs a fresh login session to reach the CLI socket.
  4. Delete the stale endpoint cache: rm -f $cache
  5. Restart the daemon on the new binary; the troupe ledger is rewritten under the new key at start.
EOT
exit $failed;
