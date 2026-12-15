package awsx

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/pfsantosdasilva/cx-case-pipeline/internal/config"
)

// ssmAPI is the subset of *ssm.Client used here.
type ssmAPI interface {
	GetParameter(ctx context.Context, in *ssm.GetParameterInput, opts ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// SSMSecrets reads decrypted SecureString parameters.
type SSMSecrets struct{ client ssmAPI }

// NewSSMSecrets builds the SSM-backed secret getter for the configured region.
func NewSSMSecrets(ctx context.Context, region string) (*SSMSecrets, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	return &SSMSecrets{client: ssm.NewFromConfig(awsCfg)}, nil
}

// GetSecret implements config.SecretGetter.
func (s *SSMSecrets) GetSecret(ctx context.Context, name string) (string, error) {
	out, err := s.client.GetParameter(ctx, &ssm.GetParameterInput{Name: aws.String(name), WithDecryption: aws.Bool(true)})
	if err != nil {
		var nf *types.ParameterNotFound
		if errors.As(err, &nf) {
			return "", config.ErrSecretNotFound
		}
		return "", fmt.Errorf("ssm get parameter: %w", err)
	}
	if out.Parameter == nil || out.Parameter.Value == nil {
		return "", config.ErrSecretNotFound
	}
	return *out.Parameter.Value, nil
}
