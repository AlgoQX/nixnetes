package learnerpreview

import (
	"reflect"
	"testing"
)

func TestCandidateRuleExact(t *testing.T) {
	for _, pin := range []string{"1.35.10+k3s1", "1.36.6+k3s1"} {
		r, e := CandidateHelperRules(pin)
		if e != nil {
			t.Fatal(e)
		}
		want := []Rule{{[]string{""}, []string{"pods"}, []string{"get"}}, {[]string{""}, []string{"pods/portforward"}, []string{"get", "create"}}}
		if !reflect.DeepEqual(r, want) {
			t.Fatalf("broad or changed rule: %+v", r)
		}
	}
	if _, e := CandidateHelperRules("latest"); e == nil {
		t.Fatal("unknown pin accepted")
	}
}
func TestCandidateArgs(t *testing.T) {
	for _, pin := range []string{"1.35.10+k3s1", "1.36.6+k3s1"} {
		for _, tc := range []struct {
			args []string
			want []string
		}{
			{[]string{"app-abc", "8080:80"}, []string{"port-forward", "--namespace=nixnetes-learner", "--address=127.0.0.1", "pod/app-abc", "8080:80"}},
			{[]string{"a.2-b", "65535:1"}, []string{"port-forward", "--namespace=nixnetes-learner", "--address=127.0.0.1", "pod/a.2-b", "65535:1"}},
		} {
			got, e := CandidateArgs(pin, tc.args, 16443, 18080)
			if e != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v %v", got, e)
			}
		}
	}
}
func TestCandidateArgsRefusals(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		api, demo int
	}{
		{"no-args", nil, 16443, 18080}, {"extra-bind", []string{"app", "8080:80", "--address=0.0.0.0"}, 16443, 18080},
		{"bind-as-pod", []string{"--address=0.0.0.0", "8080:80"}, 16443, 18080},
		{"namespace", []string{"app", "8080:80", "-n", "kube-system"}, 16443, 18080},
		{"identity", []string{"app", "8080:80", "--as=system:admin"}, 16443, 18080},
		{"kubeconfig", []string{"app", "8080:80", "--kubeconfig=/tmp/other"}, 16443, 18080},
		{"server", []string{"app", "8080:80", "--server=https://other"}, 16443, 18080},
		{"service", []string{"service/other", "8080:80"}, 16443, 18080}, {"deployment", []string{"deployment/app", "8080:80"}, 16443, 18080},
		{"path", []string{"../system", "8080:80"}, 16443, 18080}, {"url", []string{"http://example", "8080:80"}, 16443, 18080},
		{"bad-name", []string{"a..b", "8080:80"}, 16443, 18080}, {"uppercase", []string{"System", "8080:80"}, 16443, 18080},
		{"named-port", []string{"app", "8080:http"}, 16443, 18080}, {"empty-local", []string{"app", ":80"}, 16443, 18080},
		{"zero-local", []string{"app", "0:80"}, 16443, 18080}, {"zero-remote", []string{"app", "8080:0"}, 16443, 18080},
		{"privileged-local", []string{"app", "80:80"}, 16443, 18080}, {"out-of-range", []string{"app", "8080:65536"}, 16443, 18080},
		{"leading-zero", []string{"app", "08080:80"}, 16443, 18080}, {"sign", []string{"app", "8080:+80"}, 16443, 18080},
		{"port-overrides", []string{"app", "8080:80,8081:81"}, 16443, 18080}, {"extra-colon", []string{"app", "8080:80:90"}, 16443, 18080},
		{"api-port", []string{"app", "16443:80"}, 16443, 18080}, {"demo-port", []string{"app", "18080:80"}, 16443, 18080},
		{"bad-recorded", []string{"app", "8080:80"}, 0, 18080}, {"same-recorded", []string{"app", "8080:80"}, 18080, 18080},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, e := CandidateArgs("1.36.6+k3s1", tc.args, tc.api, tc.demo); e == nil || got != nil {
				t.Fatalf("accepted %v %v", got, e)
			}
		})
	}
}
