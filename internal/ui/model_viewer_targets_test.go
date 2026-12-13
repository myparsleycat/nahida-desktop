package ui

import (
	"testing"

	"github.com/myparsleycat/fairy"
	"github.com/myparsleycat/fairy/d3d"
)

func TestViewerLoadingFrameSkipsModelPipeline(t *testing.T) {
	dev, ctx, _, err := d3d.CreateDeviceWithOptions(d3d.DeviceOptions{MinFeatureLevel: d3d.FEATURE_LEVEL_11_0})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Release()
	defer ctx.Release()

	frame := fairy.SurfaceFrame{Device: dev.P, Context: ctx.P, Generation: 1}
	var pipeline viewerPipeline
	defer pipeline.release()
	var renderer viewerRenderer
	defer renderer.release()
	if err := renderer.drawModel(frame, nil, viewerDrawOptions{}, d3d.RenderTargetView{}, nil, &pipeline); err != nil {
		t.Fatal(err)
	}
	if pipeline.vs.P != nil {
		t.Fatal("the loading frame created model shaders before a scene was ready")
	}
}

func TestViewerTargetsKeepActiveSizesAcrossDraws(t *testing.T) {
	dev, ctx, _, err := d3d.CreateDeviceWithOptions(d3d.DeviceOptions{MinFeatureLevel: d3d.FEATURE_LEVEL_11_0})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Release()
	defer ctx.Release()

	resources := viewerDeviceResources{generation: 1}
	defer resources.release()
	var left, right, sameSize viewerTargetLease
	if err := resources.acquireRenderTarget(dev, &left, 16, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	if err := resources.acquireRenderTarget(dev, &right, 24, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	leftTargets, rightTargets := left.targets, right.targets
	if err := resources.acquireRenderTarget(dev, &left, 16, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	if err := resources.acquireRenderTarget(dev, &right, 24, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	if left.targets != leftTargets || right.targets != rightTargets || left.targets == right.targets {
		t.Fatal("alternating viewport sizes replaced a target or shared different sizes")
	}

	if err := resources.acquireRenderTarget(dev, &sameSize, 16, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	if sameSize.targets != leftTargets {
		t.Fatal("matching viewports did not share their targets")
	}
	resources.releaseTarget(&sameSize)
	if leftTargets.dsv.P == nil {
		t.Fatal("closing one viewport released targets still in use")
	}

	if err := resources.selectGeneration(2); err != nil {
		t.Fatal(err)
	}
	if leftTargets.dsv.P != nil || rightTargets.dsv.P != nil {
		t.Fatal("recreating the device kept the retired targets")
	}
	if err := resources.acquireRenderTarget(dev, &sameSize, 16, 12, 4, true, false); err != nil {
		t.Fatal(err)
	}
	resources.releaseTarget(&left)
	current := sameSize.targets
	if current.dsv.P == nil {
		t.Fatal("closing a viewport from the retired generation released a current target")
	}
	resources.releaseTarget(&sameSize)
	if current.dsv.P != nil {
		t.Fatal("the last viewport release kept its targets")
	}
}
