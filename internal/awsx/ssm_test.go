package awsx

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
)

type fakeSSM struct {
	out *ssm.GetParameterOutput
	err error
}

func (f fakeSSM) GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	return f.out, f.err
}

func TestSSMSecrets(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		f       fakeSSM
		want    string
		wantErr error
	}{
		{name: "found", f: fakeSSM{out: &ssm.GetParameterOutput{Parameter: &types.Parameter{Value: aws.String("v")}}}, want: "v"},
		{name: "not found", f: fakeSSM{err: &types.ParameterNotFound{}}, wantErr: config.ErrSecretNotFound},
		{name: "empty output", f: fakeSSM{out: &ssm.GetParameterOutput{}}, wantErr: config.ErrSecretNotFound},
		{name: "error", f: fakeSSM{err: boom}, wantErr: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := (&SSMSecrets{client: tt.f}).GetSecret(context.Background(), "/p")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
